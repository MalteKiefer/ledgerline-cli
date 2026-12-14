package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/MalteKiefer/ledgerline-cli/internal/api"
	"github.com/MalteKiefer/ledgerline-cli/internal/audit"
	"github.com/MalteKiefer/ledgerline-cli/internal/session"
	"github.com/MalteKiefer/ledgerline-cli/internal/ui"
)

// pollInterval is how often `auth login` polls for the owner's approval.
const pollInterval = 3 * time.Second

// loginTimeout bounds the whole approval wait. It comfortably exceeds the
// server's 60-second code lifetime so an expiring code surfaces as a clean
// server 410 rather than a client timeout.
const loginTimeout = 2 * time.Minute

// newAuthCommand builds the `auth` group.
func newAuthCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "auth",
		Short: "Authenticate with a Ledgerline server",
		Long: "Manage the local credential. `auth login` exchanges a short-lived code\n" +
			"from the web profile for a durable token; `auth status` shows who you are;\n" +
			"`auth logout` revokes and removes it.",
	}
	cmd.AddCommand(newAuthLoginCommand(), newAuthLogoutCommand(), newAuthStatusCommand(),
		newAuthUnlockCommand(), newAuthLockCommand())
	return cmd
}

// newAuthUnlockCommand caches the vault key so decrypting commands skip the
// passphrase prompt for a window.
func newAuthUnlockCommand() *cobra.Command {
	var remember string
	cmd := &cobra.Command{
		Use:   "unlock",
		Short: "Cache the vault key so decrypting commands don't re-prompt",
		Long: "Prompt for the vault passphrase once and cache the derived key for a\n" +
			"window (default 24h) so gallery/files/todo commands run without asking\n" +
			"again. Caching requires an OS keychain. Each use checks the device\n" +
			"and current vault envelope online. Run 'auth lock' to clear the key.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			dur, err := parseRemember(remember)
			if err != nil {
				return err
			}
			client, err := authedClient(cmd.Context())
			if err != nil {
				return err
			}
			status, err := client.Vault(cmd.Context())
			if err != nil {
				return err
			}
			vk, err := promptForEnvelope(cmd, status)
			if err != nil {
				return err
			}
			defer clear(vk)
			out := cmd.OutOrStdout()
			expires := time.Now().Add(dur)
			if err := session.SaveVaultKey(vk, expires, client.VaultBinding(status)); err != nil {
				if errors.Is(err, session.ErrNoKeychainForVaultKey) {
					fmt.Fprintln(out, "No OS keychain available — not caching the vault key (it would be plaintext on disk).")
					fmt.Fprintln(out, "You'll be asked for the passphrase each time. This is the safe default on headless hosts.")
					return nil
				}
				return fmt.Errorf("cache vault key: %w", err)
			}
			fmt.Fprintf(out, "Vault unlocked. Key cached until %s, in the OS keychain.\n",
				expires.Format("2006-01-02 15:04"))
			return nil
		},
	}
	cmd.Flags().StringVar(&remember, "remember", "24h", "how long to cache the key (e.g. 12h, 24h, 7d, 4w)")
	return cmd
}

// newAuthLockCommand clears any cached vault key.
func newAuthLockCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "lock",
		Short: "Clear the cached vault key (keeps you logged in)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := session.ClearVaultKey(); err != nil {
				return err
			}
			fmt.Fprintln(cmd.OutOrStdout(), "Vault key cleared.")
			return nil
		},
	}
}

// parseRemember parses a cache window: a Go duration, or Nd / Nw for days/weeks.
func parseRemember(s string) (time.Duration, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 24 * time.Hour, nil
	}
	if len(s) > 1 && (s[len(s)-1] == 'd' || s[len(s)-1] == 'w') {
		n, err := strconv.Atoi(s[:len(s)-1])
		if err != nil || n <= 0 {
			return 0, fmt.Errorf("invalid duration %q", s)
		}
		unit := 24 * time.Hour
		if s[len(s)-1] == 'w' {
			unit = 7 * 24 * time.Hour
		}
		if int64(n) > int64((1<<63-1)/unit) {
			return 0, errors.New("cache duration too large")
		}
		return time.Duration(n) * unit, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil || d < time.Second {
		return 0, fmt.Errorf("invalid duration %q (try 12h, 24h, 7d, 4w)", s)
	}
	return d, nil
}

// newAuthLoginCommand implements the copy/paste pairing flow.
func newAuthLoginCommand() *cobra.Command {
	var serverFlag, deviceFlag string

	cmd := &cobra.Command{
		Use:     "login",
		Aliases: []string{"pair"},
		Short:   "Authenticate using a code from the web app",
		Long: "Log in with a one-time code. In the Ledgerline web profile, open the\n" +
			"\"Command-line client\" card and generate a code, then paste it here. The\n" +
			"code is valid for 60 seconds; after pasting it, approve the device in the\n" +
			"web app and this command completes automatically.\n\n" +
			"Authentication is zero-knowledge: the token proves identity only and never\n" +
			"unlocks your vault.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runLogin(cmd, serverFlag, deviceFlag)
		},
	}

	cmd.Flags().StringVar(&serverFlag, "server", "", "server base URL (e.g. https://ledger.example.com); prompted if omitted")

	cmd.Flags().StringVar(&deviceFlag, "device-name", defaultDeviceName(), "name shown for this device in the web app")
	return cmd
}

// runLogin drives the full claim → approve → collect exchange.
func runLogin(cmd *cobra.Command, serverFlag, deviceFlag string) error {
	in := cmd.InOrStdin()
	out := cmd.OutOrStdout()

	server := serverFlag
	if server == "" {
		v, err := ui.Prompt(in, out, "Server URL: ")
		if err != nil {
			return err
		}
		server = v
	}

	client, err := newAPIClient(server)
	if err != nil {
		return err
	}

	fmt.Fprint(out, "One-time code (from the web profile): ")
	code, err := readPassword(in)
	fmt.Fprintln(out)
	if err != nil {
		return err
	}
	code = strings.TrimSpace(code)
	if code == "" {
		return errors.New("no code entered")
	}

	ctx, cancel := context.WithTimeout(cmd.Context(), loginTimeout)
	defer cancel()

	// Step 1 — claim the pasted code.
	if err := client.ClaimPair(ctx, code, deviceFlag); err != nil {
		return claimError(err)
	}

	fmt.Fprintf(out, "Code accepted. Approve \"%s\" in the web app to continue.\n", deviceFlag)

	// Step 2 — poll until the owner approves and a token is issued.
	result, err := pollUntilApproved(ctx, client, code, out)
	if err != nil {
		return err
	}

	// Step 3 — confirm the token works, then persist the session.
	authed, err := newAPIClient(server, api.WithToken(result.Token))
	if err != nil {
		return err
	}
	stored := false
	defer func() {
		if !stored {
			revokeCtx, stop := context.WithTimeout(context.Background(), 10*time.Second)
			defer stop()
			if err := authed.Logout(revokeCtx); err != nil && api.Status(err) != 401 {
				fmt.Fprintln(out, "Could not revoke the unused token. Remove this device in your web profile.")
			}
		}
	}()
	user, _, wipe, err := authed.Me(ctx)
	if err != nil {
		return fmt.Errorf("token verification failed: %w", err)
	}

	if wipe || user.ID != result.User.ID {
		return errors.New("pairing revoked or account verification failed")
	}
	saved, err := session.Save(session.Session{
		ServerURL: authed.BaseURL(),
		UserID:    user.ID,
		UserName:  user.Name,
		UserEmail: user.Email,
		Token:     result.Token,
	})
	if err != nil {
		return fmt.Errorf("could not store credential: %w", err)
	}

	stored = true
	// Audit the successful pairing (server host + identity id — non-secret; the
	// token itself is never logged, §18).
	auditLog().Log(audit.Event{
		Event: "auth.login", Outcome: audit.OutcomeOK,
		Target: authed.BaseURL(), Detail: fmt.Sprintf("user #%d via %s", user.ID, string(saved.Backend)),
	})

	fmt.Fprintf(out, "Logged in as %s <%s> on %s.\n", user.Name, user.Email, authed.BaseURL())
	fmt.Fprintf(out, "Token stored in the %s.\n", string(saved.Backend))
	return nil
}

// pollUntilApproved loops the poll endpoint, showing a spinner, until the code
// is approved (returns the token) or fails (expired/rejected/timeout).
func pollUntilApproved(ctx context.Context, client *api.Client, code string, out io.Writer) (*api.PairResult, error) {
	spinner := ui.NewSpinner(out, "Waiting for approval…")
	spinner.Start()
	defer spinner.Stop()

	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()

	for {
		status, result, err := client.PollPair(ctx, code)
		if err != nil {
			return nil, pollError(err)
		}
		if status == api.PairApproved {
			return result, nil
		}

		select {
		case <-ctx.Done():
			return nil, errors.New("timed out waiting for approval; the code may have expired (valid for 60 seconds)")
		case <-ticker.C:
		}
	}
}

// newAuthLogoutCommand revokes and clears the local credential.
func newAuthLogoutCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "logout",
		Short: "Revoke and remove the local credential",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			out := cmd.OutOrStdout()

			sess, err := session.Load()
			if errors.Is(err, session.ErrNotAuthenticated) {
				if err := session.Clear(); err != nil {
					return err
				}
				purgeShardCaches()
				fmt.Fprintln(out, "No usable credential. Remaining local state cleared.")
				return nil
			}
			if err != nil {
				return err
			}

			// Best-effort server-side revocation — always clear locally regardless.
			if client, cerr := newAPIClient(sess.ServerURL, api.WithToken(sess.Token)); cerr == nil {
				ctx, cancel := context.WithTimeout(cmd.Context(), 15*time.Second)
				defer cancel()
				if rerr := client.Logout(ctx); rerr != nil && api.Status(rerr) != 401 {
					fmt.Fprintf(out, "Warning: server-side revocation failed (%v); clearing locally anyway.\n", rerr)
				}
			}

			if err := session.Clear(); err != nil {
				return fmt.Errorf("could not clear local credential: %w", err)
			}
			purgeShardCaches()
			auditLog().Log(audit.Event{Event: "auth.logout", Outcome: audit.OutcomeOK})
			fmt.Fprintln(out, "Logged out.")
			return nil
		},
	}
}

// newAuthStatusCommand shows the current authentication state.
func newAuthStatusCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "Show the current authentication state and identity",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			out := cmd.OutOrStdout()

			sess, err := session.Load()
			if errors.Is(err, session.ErrNotAuthenticated) {
				fmt.Fprintln(out, "Not authenticated. Run 'ledgerline-cli auth login'.")
				return nil
			}
			if err != nil {
				return err
			}

			client, err := newAPIClient(sess.ServerURL, api.WithToken(sess.Token))
			if err != nil {
				return err
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), 15*time.Second)
			defer cancel()

			user, usage, wipe, err := client.Me(ctx)
			if err != nil {
				if api.Status(err) == 401 {
					// Revoked from the web or expired — clear local state cleanly.
					if err := session.Clear(); err != nil {
						return err
					}
					fmt.Fprintln(out, "Stored credential is no longer valid (revoked or expired).")
					fmt.Fprintln(out, "Local credential and cached key cleared. Run 'ledgerline-cli auth login'.")
					return nil
				}
				return err
			}

			if wipe {
				return wipedError()
			}
			if user.ID != sess.UserID {
				return errors.New("session identity mismatch")
			}
			fmt.Fprintf(out, "Authenticated as %s <%s> (id %d)\n", user.Name, user.Email, user.ID)
			fmt.Fprintf(out, "Server:  %s\n", sess.ServerURL)
			fmt.Fprintf(out, "Token:   stored in the %s\n", string(sess.Backend))
			fmt.Fprintf(out, "Usage:   %s in files, %s in gallery\n", humanBytes(usage.Files), humanBytes(usage.Gallery))
			if vk, expiry, verr := cachedVaultKey(ctx, client); verr == nil {
				clear(vk)
				fmt.Fprintf(out, "Vault:   unlocked (key cached until %s)\n", expiry.Format("2006-01-02 15:04"))
			} else if !errors.Is(verr, session.ErrNoVaultKey) {
				return verr
			} else {
				fmt.Fprintln(out, "Vault:   locked (passphrase required; run 'auth unlock' to cache)")
			}
			return nil
		},
	}
}

// claimError translates a claim failure into a user-facing message.
func claimError(err error) error {
	switch api.Status(err) {
	case 410:
		return errors.New("the code is expired, unknown, or already used — generate a fresh one in the web profile")
	case 429:
		return errors.New("too many attempts; wait a moment and try again")
	default:
		return err
	}
}

// pollError translates a poll failure into a user-facing message.
func pollError(err error) error {
	switch api.Status(err) {
	case 410:
		return errors.New("the pairing was rejected or the code expired; run login again")
	default:
		return err
	}
}

// defaultDeviceName builds a recognisable per-machine device label.
func defaultDeviceName() string {
	host, err := os.Hostname()
	if err != nil || host == "" {
		return "ledgerline-cli"
	}
	return "ledgerline-cli@" + host
}

// humanBytes formats a byte count with a binary unit suffix.
func humanBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}
