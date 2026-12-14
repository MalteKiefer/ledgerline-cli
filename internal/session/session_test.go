package session

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/zalando/go-keyring"
)

// isolate points the config directory at a temp dir and uses the in-memory
// keyring mock so tests never touch the real OS keychain.
func isolate(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("LEDGERLINE_CLI_CONFIG_DIR", dir)
	keyring.MockInit()
	return dir
}

func sample() Session {
	return Session{
		ServerURL: "https://ledger.example.com",
		UserID:    42,
		UserName:  "Ada",
		UserEmail: "ada@example.com",
		Token:     "secret-bearer-token",
	}
}

func TestSaveLoadRoundTripUsesKeyring(t *testing.T) {
	dir := isolate(t)

	saved, err := Save(sample())
	if err != nil {
		t.Fatalf("Save: %v", err)
	}
	if saved.Backend != BackendKeyring {
		t.Fatalf("backend = %q, want keyring", saved.Backend)
	}

	// The token must NOT be written to the plaintext config file.
	raw, err := os.ReadFile(filepath.Join(dir, fileName))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "secret-bearer-token") {
		t.Fatal("token leaked into the plaintext config file")
	}

	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	for name := range fields {
		switch name {
		case "server_url", "user_id", "user_name", "user_email", "backend":
		default:
			t.Fatalf("unexpected session field on disk: %s", name)
		}
	}
	got, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got.Token != "secret-bearer-token" || got.UserEmail != "ada@example.com" {
		t.Fatalf("round trip mismatch: %+v", got)
	}
}

func TestConfigFilePermissions(t *testing.T) {
	dir := isolate(t)
	if _, err := Save(sample()); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(dir, fileName))
	if err != nil {
		t.Fatal(err)
	}
	if !info.Mode().IsRegular() {
		t.Fatal("expected a regular session file")
	}
	// Windows reports only the read-only attribute through FileMode. Access is governed by ACLs.
	if perm := info.Mode().Perm(); runtime.GOOS != "windows" && perm != 0o600 {
		t.Fatalf("config perms = %o, want 600", perm)
	}
}

func TestLoadWithoutSessionIsNotAuthenticated(t *testing.T) {
	isolate(t)
	if _, err := Load(); !errors.Is(err, ErrNotAuthenticated) {
		t.Fatalf("Load on empty = %v, want ErrNotAuthenticated", err)
	}
}

func TestClearRemovesEverything(t *testing.T) {
	dir := isolate(t)
	if _, err := Save(sample()); err != nil {
		t.Fatal(err)
	}
	if err := Clear(); err != nil {
		t.Fatalf("Clear: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, fileName)); !os.IsNotExist(err) {
		t.Fatal("config file survived Clear")
	}
	if _, err := Load(); !errors.Is(err, ErrNotAuthenticated) {
		t.Fatalf("Load after Clear = %v", err)
	}
	// Clearing again is a no-op, not an error.
	if err := Clear(); err != nil {
		t.Fatalf("second Clear: %v", err)
	}
}

func TestVaultKeyCacheRoundTrip(t *testing.T) {
	isolate(t)
	if _, err := Save(sample()); err != nil {
		t.Fatal(err)
	}
	vk := rep32(0x5a)
	if err := SaveVaultKey(vk, timeNowPlus(time.Hour), [32]byte{1}); err != nil {
		t.Fatalf("SaveVaultKey: %v", err)
	}
	got, exp, err := LoadVaultKey(testBinding)
	if err != nil {
		t.Fatalf("LoadVaultKey: %v", err)
	}
	if string(got) != string(vk) || exp.Before(timeNowPlus(time.Minute)) {
		t.Fatalf("cache mismatch: got %x exp %v", got, exp)
	}
}

func TestVaultKeyCacheExpires(t *testing.T) {
	isolate(t)
	Save(sample())
	if err := SaveVaultKey(rep32(1), timeNowPlus(-time.Hour), [32]byte{1}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := LoadVaultKey(testBinding); !errors.Is(err, ErrNoVaultKey) {
		t.Fatalf("expired cache should be ErrNoVaultKey, got %v", err)
	}
}

func TestLogoutClearsVaultKey(t *testing.T) {
	isolate(t)
	Save(sample())
	SaveVaultKey(rep32(2), timeNowPlus(time.Hour), [32]byte{1})
	if err := Clear(); err != nil {
		t.Fatal(err)
	}
	if _, _, err := LoadVaultKey(testBinding); !errors.Is(err, ErrNoVaultKey) {
		t.Fatalf("logout should clear the vault key, got %v", err)
	}
}

func rep32(b byte) []byte {
	out := make([]byte, 32)
	for i := range out {
		out[i] = b
	}
	return out
}

func timeNowPlus(d time.Duration) time.Time { return time.Now().Add(d) }

func testBinding() ([32]byte, error) { return [32]byte{1}, nil }

func TestKeyringUnavailableNeverStoresBearer(t *testing.T) {
	dir := isolate(t)
	keyring.MockInitWithError(errors.New("locked"))
	if _, err := Save(sample()); err == nil {
		t.Fatal("expected unavailable keyring error")
	}
	if _, err := os.Stat(filepath.Join(dir, fileName)); !os.IsNotExist(err) {
		t.Fatal("unexpected fallback file")
	}
}

func TestCacheRequiresCurrentOnlineBinding(t *testing.T) {
	isolate(t)
	if _, err := Save(sample()); err != nil {
		t.Fatal(err)
	}
	if err := SaveVaultKey(rep32(1), timeNowPlus(time.Hour), [32]byte{1}); err != nil {
		t.Fatal(err)
	}
	unavailable := errors.New("offline")
	if vk, _, err := LoadVaultKey(func() ([32]byte, error) { return [32]byte{}, unavailable }); vk != nil || !errors.Is(err, unavailable) {
		t.Fatal("released offline key")
	}
	if vk, _, err := LoadVaultKey(func() ([32]byte, error) { return [32]byte{2}, nil }); vk != nil || !errors.Is(err, ErrNoVaultKey) {
		t.Fatal("released stale key")
	}
	if vk, _, err := LoadVaultKey(testBinding); vk != nil || !errors.Is(err, ErrNoVaultKey) {
		t.Fatal("did not evict rotated key")
	}
}
