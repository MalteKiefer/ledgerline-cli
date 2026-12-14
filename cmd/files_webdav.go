package cmd

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/MalteKiefer/ledgerline-cli/internal/audit"
	"github.com/MalteKiefer/ledgerline-cli/internal/webdavfs"
)

// A DAV mount has its own one-time password, never the API token or vault key.
func newFilesWebdavCommand() *cobra.Command {
	var addr, user string
	var readOnly bool
	cmd := &cobra.Command{
		Use: "webdav", Short: "Mount encrypted files locally over read-only WebDAV",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			host, port, err := net.SplitHostPort(addr)
			if err != nil || !isLoopbackHost(host) {
				return errors.New("--addr requires a loopback host and port")
			}
			if host == "localhost" {
				host = "127.0.0.1"
			}
			if !readOnly {
				return errors.New("the encrypted WebDAV mount is read-only")
			}
			if user == "" || strings.Trim(user, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_.-") != "" {
				return errors.New("invalid WebDAV username")
			}
			password, err := randomPassword()
			if err != nil {
				return err
			}
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			client, err := authedClient(ctx)
			if err != nil {
				return err
			}
			vk, err := unlockVault(cmd, client)
			if err != nil {
				return err
			}
			defer clear(vk)
			handler, err := webdavfs.New(ctx, client, vk, shardCache("files-shards"))
			if err != nil {
				return err
			}
			listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", net.JoinHostPort(host, port))
			if err != nil {
				return err
			}
			bound := listener.Addr().String()
			server := &http.Server{
				Handler:           localDAV(bound, basicAuth(user, password, handler)),
				BaseContext:       func(net.Listener) context.Context { return ctx },
				ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second,
				WriteTimeout: 10 * time.Minute, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 32 << 10,
				ErrorLog: log.New(io.Discard, "", 0),
			}
			url := "http://" + bound + "/"
			out := cmd.OutOrStdout()
			fmt.Fprintf(out, "Serving read-only WebDAV at %s\nUser: %s\nPassword: %s\n", url, user, password)
			fmt.Fprint(out, mountHint(url, user))
			fmt.Fprintln(out, "Press Ctrl-C to stop.")
			auditLog().Log(audit.Event{Event: "files.webdav.serve", Outcome: audit.OutcomeStart, Detail: "read_only=true auth=true"})
			done := make(chan error, 1)
			go func() { done <- server.Serve(listener) }()
			select {
			case err := <-done:
				stop()
				_ = server.Shutdown(context.Background())
				return err
			case <-ctx.Done():
				// Finish handlers before clearing the shared vault key.
				err := server.Shutdown(context.Background())
				if err == nil {
					auditLog().Log(audit.Event{Event: "files.webdav.serve", Outcome: audit.OutcomeOK})
				}
				return err
			}
		},
	}
	cmd.Flags().StringVar(&addr, "addr", "127.0.0.1:9800", "loopback address to serve on (host:port)")
	cmd.Flags().StringVar(&user, "user", "ledgerline", "Basic-auth username")
	cmd.Flags().BoolVar(&readOnly, "read-only", true, "only read-only mounts are supported")
	return cmd
}

func localDAV(bound string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "private, no-store")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if r.Host != bound || r.Header.Get("Origin") != "" {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// isLoopbackHost reports whether the bind host stays on this machine. An empty
// host or 0.0.0.0/:: means "all interfaces", which is not loopback.
func isLoopbackHost(host string) bool {
	if host == "" {
		return false
	}
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// randomPassword mints a single-run credential for the local endpoint. It is
// printed once and never stored, so it cannot leak from disk.
func randomPassword() (string, error) {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

// basicAuth wraps next with a constant-time Basic-auth check.
func basicAuth(user, password string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotUser, gotPass, ok := r.BasicAuth()
		userOK := subtle.ConstantTimeCompare([]byte(gotUser), []byte(user)) == 1
		passOK := subtle.ConstantTimeCompare([]byte(gotPass), []byte(password)) == 1
		if !ok || !userOK || !passOK {
			w.Header().Set("WWW-Authenticate", `Basic realm="ledgerline"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// mountHint prints the platform's mount command, since that is the step every
// user needs next and it differs per OS.
func mountHint(url, user string) string {
	var b strings.Builder
	b.WriteString("\nMount it with:\n")
	switch runtime.GOOS {
	case "windows":
		// net use prompts for the password when only the user is given.
		b.WriteString("  net use Z: " + strings.TrimSuffix(url, "/") + " /user:" + user + "\n")
		b.WriteString("  (unmount: net use Z: /delete)\n")
	case "darwin":
		b.WriteString("  Finder: Go > Connect to Server > " + url + "\n")
		b.WriteString("  or: mount_webdav -i " + url + " /Volumes/ledgerline\n")
	default:
		b.WriteString("  gio mount " + strings.Replace(url, "http://", "dav://", 1) + "\n")
		b.WriteString("  or: sudo mount -t davfs " + url + " /mnt/ledgerline\n")
	}
	return b.String()
}
