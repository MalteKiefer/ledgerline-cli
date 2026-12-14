package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zalando/go-keyring"

	"github.com/MalteKiefer/ledgerline-cli/internal/api"
	"github.com/MalteKiefer/ledgerline-cli/internal/session"
)

// TestAuthLoginEndToEnd drives the login command against a mock server that
// behaves like the real pairing API: claim → poll(approved) → me. It asserts the
// session is persisted and the identity is reported.
func TestAuthLoginEndToEnd(t *testing.T) {
	t.Setenv("LEDGERLINE_CLI_CONFIG_DIR", t.TempDir())
	keyring.MockInit()

	var claimed bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/auth/pair":
			claimed = true
			w.Write([]byte(`{"status":"pending"}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/auth/pair/collect":
			if !claimed {
				t.Error("polled before claiming")
			}
			w.Write([]byte(`{"status":"approved","token":"tok-live","user":{"id":9,"name":"Grace","email":"grace@example.com"}}`))
		case r.URL.Path == "/api/v1/me":
			if r.Header.Get("Authorization") != "Bearer tok-live" {
				t.Errorf("me without bearer: %q", r.Header.Get("Authorization"))
			}
			w.Write([]byte(`{"user":{"id":9,"name":"Grace","email":"grace@example.com"},"usage":{"files":0,"gallery":0}}`))
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
	}))
	defer srv.Close()

	root := NewRootCommand()
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&out)
	// Keep the one-time credential out of process arguments.
	root.SetIn(strings.NewReader("pasted-code\n"))
	root.SetArgs([]string{"auth", "login", "--server", srv.URL, "--device-name", "ci-runner"})

	if err := root.Execute(); err != nil {
		t.Fatalf("login: %v\noutput:\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), "Logged in as Grace") {
		t.Fatalf("unexpected output:\n%s", out.String())
	}

	// The session is now usable by `auth status`.
	out.Reset()
	root2 := NewRootCommand()
	root2.SetOut(&out)
	root2.SetErr(&out)
	root2.SetArgs([]string{"auth", "status"})
	if err := root2.Execute(); err != nil {
		t.Fatalf("status: %v", err)
	}
	if !strings.Contains(out.String(), "grace@example.com") {
		t.Fatalf("status did not show identity:\n%s", out.String())
	}
}

// TestAuthLoginExpiredCode asserts a 410 on claim yields a clear message.
func TestAuthLoginExpiredCode(t *testing.T) {
	t.Setenv("LEDGERLINE_CLI_CONFIG_DIR", t.TempDir())
	keyring.MockInit()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusGone)
	}))
	defer srv.Close()

	root := NewRootCommand()
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetIn(strings.NewReader("old\n"))
	root.SetArgs([]string{"auth", "pair", "--server", srv.URL})

	err := root.Execute()
	if err == nil || !strings.Contains(err.Error(), "expired") {
		t.Fatalf("expected an expiry error, got %v", err)
	}
}

func TestAuthCannotCacheAcrossRotationOrRevocation(t *testing.T) {
	t.Setenv("LEDGERLINE_CLI_CONFIG_DIR", t.TempDir())
	keyring.MockInit()
	var version atomic.Uint64
	version.Store(1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/vault":
			v := version.Load()
			if v == 3 {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_ = json.NewEncoder(w).Encode(api.VaultStatus{Version: v, Configured: true})
		default:
			t.Error("unexpected request")
		}
	}))
	defer srv.Close()
	client, err := newAPIClient(srv.URL, api.WithToken("tok"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := session.Save(session.Session{ServerURL: srv.URL, UserID: 1, Token: "tok"}); err != nil {
		t.Fatal(err)
	}
	save := func() {
		binding := client.VaultBinding(api.VaultStatus{Configured: true, Version: version.Load()})
		if err := session.SaveVaultKey(bytes.Repeat([]byte{7}, 32), time.Now().Add(time.Hour), binding); err != nil {
			t.Fatal(err)
		}
	}
	save()
	if vk, _, err := cachedVaultKey(t.Context(), client); err != nil || len(vk) != 32 {
		t.Fatal("fresh key unavailable")
	}
	version.Store(2)
	if vk, _, err := cachedVaultKey(t.Context(), client); !errors.Is(err, session.ErrNoVaultKey) || vk != nil {
		t.Fatal("stale key accepted")
	}
	save()
	version.Store(3)
	if vk, _, err := cachedVaultKey(t.Context(), client); api.Status(err) != 401 || vk != nil {
		t.Fatal("revoked client accepted")
	}
	if _, err := session.Load(); !errors.Is(err, session.ErrNotAuthenticated) {
		t.Fatal("revoked token retained")
	}
}

func TestServiceChecksRotationWipeRevocation(t *testing.T) {
	for _, event := range []string{"rotation", "wipe", "revocation"} {
		t.Run(event, func(t *testing.T) {
			t.Setenv("LEDGERLINE_CLI_CONFIG_DIR", t.TempDir())
			keyring.MockInit()
			var probes atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/v1/vault":
					v := uint64(1)
					if event == "rotation" && probes.Load() >= 2 {
						v++
					}
					_ = json.NewEncoder(w).Encode(api.VaultStatus{Version: v, Configured: true})
				case "/api/v1/device/heartbeat":
					var body map[string]string
					if r.Method != "POST" || json.NewDecoder(r.Body).Decode(&body) != nil {
						t.Error("wrong heartbeat protocol")
					}
					if body["state"] == "syncing" {
						if body["detail"] != "files" {
							t.Error("unexpected sync detail")
						}
						if probes.Add(1) >= 2 {
							switch event {
							case "wipe":
								_, _ = w.Write([]byte(`{"wipe":true}`))
								return
							case "revocation":
								w.WriteHeader(http.StatusUnauthorized)
								return
							}
						}
					}
					_, _ = w.Write([]byte(`{"wipe":false}`))
				default:
					t.Error("unexpected request")
				}
			}))
			defer srv.Close()
			client, err := newAPIClient(srv.URL, api.WithToken("tok"))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := session.Save(session.Session{ServerURL: srv.URL, UserID: 1, Token: "tok"}); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			err = runWithServiceChecks(ctx, client, api.VaultStatus{Configured: true, Version: 1}, 10*time.Millisecond, func(ctx context.Context) error {
				<-ctx.Done()
				return nil
			})
			if err == nil || ctx.Err() != nil || probes.Load() < 2 {
				t.Fatalf("service did not stop correctly: %v", err)
			}
			_, err = session.Load()
			if (event == "rotation") != (err == nil) {
				t.Fatalf("unexpected credential state: %v", err)
			}
		})
	}
}
