// Package session keeps bearer credentials and cached vault keys exclusively
// in the OS keychain. The local config contains only account metadata.
package session

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/zalando/go-keyring"

	"github.com/MalteKiefer/ledgerline-cli/internal/config"
)

// keyringService is the collection name used in the OS keychain.
const keyringService = "ledgerline-cli"

// fileName holds the non-secret session metadata.
const fileName = "config.json"

// Backend identifies where the bearer token is stored.
type Backend string

const (
	// BackendKeyring means the token lives in the OS keychain.
	BackendKeyring Backend = "keyring"
)

// ErrNotAuthenticated is returned by Load when no session is stored.
var ErrNotAuthenticated = errors.New("not authenticated")

// Session is the persisted login state. The Token field is never written to the
// plaintext config file; it is fetched from / stored to the chosen backend.
type Session struct {
	ServerURL string `json:"server_url"`
	UserID    int64  `json:"user_id"`
	UserName  string `json:"user_name"`
	UserEmail string `json:"user_email"`
	Token     string `json:"-"`

	// Backend records where the token is stored so `auth status` can report it
	// and Clear can undo the right thing. Persisted in config.json.
	Backend Backend `json:"backend"`
}

// diskState deliberately cannot serialize secrets.
type diskState struct {
	ServerURL string  `json:"server_url"`
	UserID    int64   `json:"user_id"`
	UserName  string  `json:"user_name"`
	UserEmail string  `json:"user_email"`
	Backend   Backend `json:"backend"`
}

// keyringUser derives the keychain account name from the server URL so multiple
// servers can be stored side by side without collision.
func keyringUser(serverURL string) string { return serverURL }

// vaultKeyringUser is the keychain account for a cached vault key (kept distinct
// from the token account).
func vaultKeyringUser(serverURL string) string { return "vault:" + serverURL }

// ErrNoVaultKey means no valid cached vault key is available (absent or expired).
var ErrNoVaultKey = errors.New("no cached vault key")

// ErrNoKeychainForVaultKey means the vault key cannot be cached because no OS
// keychain is available (caching to a file would store the master key plaintext).
var ErrNoKeychainForVaultKey = errors.New("cannot cache the vault key without an OS keychain")

// ErrNoImmichKey means no Immich API key is stored for the given server.
var ErrNoImmichKey = errors.New("no saved Immich API key")

// ErrNoKeychainForImmichKey means the Immich API key cannot be saved because no
// OS keychain is available (a plaintext-file fallback would defeat the point of
// storing the secret at rest safely).
var ErrNoKeychainForImmichKey = errors.New("cannot save the Immich API key without an OS keychain")

// immichKeyringUser is the keychain account for a saved Immich API key, kept
// distinct from the token/vault accounts and namespaced by the Immich base URL
// so keys for different Immich servers do not collide.
func immichKeyringUser(immichURL string) string { return "immich:" + immichURL }

// SaveImmichKey stores an Immich API key in the OS keychain, keyed by the Immich
// base URL. It requires a real keychain — there is no plaintext-file fallback for
// a third-party secret.
func SaveImmichKey(immichURL, key string) error {
	if err := keyring.Set(keyringService, immichKeyringUser(immichURL), key); err != nil {
		return ErrNoKeychainForImmichKey
	}
	return nil
}

// LoadImmichKey returns the Immich API key saved for immichURL, or ErrNoImmichKey
// when none is stored (or no keychain is available).
func LoadImmichKey(immichURL string) (string, error) {
	k, err := keyring.Get(keyringService, immichKeyringUser(immichURL))
	if err != nil || k == "" {
		return "", ErrNoImmichKey
	}
	return k, nil
}

// ClearImmichKey removes the Immich API key saved for immichURL (no error if none).
func ClearImmichKey(immichURL string) error {
	_ = keyring.Delete(keyringService, immichKeyringUser(immichURL))
	return nil
}

// Save fails closed if no OS keychain is available.
func Save(s Session) (Session, error) {
	if s.ServerURL == "" || s.Token == "" || s.UserID <= 0 {
		return s, ErrNotAuthenticated
	}
	dir, err := config.Dir()
	if err != nil {
		return s, err
	}
	path := filepath.Join(dir, fileName)
	state := diskState{ServerURL: s.ServerURL, UserID: s.UserID, UserName: s.UserName, UserEmail: s.UserEmail, Backend: BackendKeyring}
	if err := keyring.Set(keyringService, keyringUser(s.ServerURL), s.Token); err != nil {
		return s, errors.New("OS keychain unavailable; refusing to store a plaintext bearer")
	}
	if err := writeState(path, state); err != nil {
		_ = keyring.Delete(keyringService, keyringUser(s.ServerURL))
		return s, err
	}
	_ = keyring.Delete(keyringService, vaultKeyringUser(s.ServerURL))
	s.Backend = BackendKeyring
	return s, nil
}

// Load restores the stored session, resolving the token from its backend.
// It returns ErrNotAuthenticated when nothing is stored.
func Load() (Session, error) {
	dir, err := config.Dir()
	if err != nil {
		return Session{}, err
	}

	state, err := readState(filepath.Join(dir, fileName))
	if err != nil {
		return Session{}, err
	}

	s := Session{
		ServerURL: state.ServerURL,
		UserID:    state.UserID,
		UserName:  state.UserName,
		UserEmail: state.UserEmail,
		Backend:   state.Backend,
	}

	if state.Backend != BackendKeyring || s.UserID <= 0 {
		return Session{}, ErrNotAuthenticated
	}
	token, err := keyring.Get(keyringService, keyringUser(state.ServerURL))
	if errors.Is(err, keyring.ErrNotFound) {
		return Session{}, ErrNotAuthenticated
	}
	if err != nil {
		return Session{}, errors.New("cannot read OS keychain")
	}
	s.Token = token
	if s.Token == "" {
		return Session{}, ErrNotAuthenticated
	}
	return s, nil
}

// Clear removes the stored session from both the keychain and disk. It is
// idempotent: clearing an already-empty session is not an error.
func Clear() error {
	dir, err := config.Dir()
	if err != nil {
		return err
	}

	path := filepath.Join(dir, fileName)
	var result error
	if state, err := readState(path); err == nil {
		for _, account := range []string{keyringUser(state.ServerURL), vaultKeyringUser(state.ServerURL)} {
			if err := keyring.Delete(keyringService, account); err != nil && !errors.Is(err, keyring.ErrNotFound) {
				result = errors.New("could not remove all Ledgerline credentials from the OS keychain")
			}
		}
	}
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return errors.Join(result, err)
	}
	return result
}

// WipeLocal removes only Ledgerline state. Never erase the config directory
// itself: the override may point to a shared directory. Preserve certificate pins.
func WipeLocal() error {
	dir, err := config.Dir()
	if err != nil {
		return err
	}
	result := Clear()
	for _, name := range []string{"cache", "sync-state", "immich-import", "settings.json", "audit.log", "audit.log.1"} {
		result = errors.Join(result, os.RemoveAll(filepath.Join(dir, name)))
	}
	return result
}

// The expiry is kept in the same keychain record as the key. Editing config
// files cannot extend it. Binding includes the live token and vault envelope.
type cachedKey struct {
	Key     []byte
	Binding [32]byte
	Expires int64
}

// SaveVaultKey stores a short lived, device bound keychain entry.
func SaveVaultKey(vk []byte, expires time.Time, binding [32]byte) error {
	s, err := Load()
	if err != nil {
		return err
	}
	if len(vk) != 32 || binding == ([32]byte{}) {
		return ErrNoVaultKey
	}
	raw, err := json.Marshal(cachedKey{Key: vk, Binding: binding, Expires: expires.Unix()})
	if err != nil {
		return err
	}
	defer clear(raw)
	if err := keyring.Set(keyringService, vaultKeyringUser(s.ServerURL), string(raw)); err != nil {
		return ErrNoKeychainForVaultKey
	}
	return nil
}

// LoadVaultKey requires an online check before releasing a cached key. A
// network failure never permits offline unlock. Legacy, rotated and expired
// entries are discarded.
func LoadVaultKey(liveBinding func() ([32]byte, error)) ([]byte, time.Time, error) {
	dir, err := config.Dir()
	if err != nil {
		return nil, time.Time{}, err
	}
	state, err := readState(filepath.Join(dir, fileName))
	if err != nil || state.Backend != BackendKeyring {
		return nil, time.Time{}, ErrNoVaultKey
	}
	account := vaultKeyringUser(state.ServerURL)
	raw, err := keyring.Get(keyringService, account)
	if err != nil {
		return nil, time.Time{}, ErrNoVaultKey
	}
	var entry cachedKey
	if json.Unmarshal([]byte(raw), &entry) == nil && len(entry.Key) == 32 && entry.Expires > time.Now().Unix() {
		binding, err := liveBinding()
		if err != nil {
			clear(entry.Key)
			return nil, time.Time{}, err
		}
		if binding != ([32]byte{}) && binding == entry.Binding && entry.Expires > time.Now().Unix() {
			return entry.Key, time.Unix(entry.Expires, 0), nil
		}
	}
	clear(entry.Key)
	_ = keyring.Delete(keyringService, account)
	return nil, time.Time{}, ErrNoVaultKey
}

// ClearVaultKey keeps the login intact.
func ClearVaultKey() error {
	dir, err := config.Dir()
	if err != nil {
		return err
	}
	state, err := readState(filepath.Join(dir, fileName))
	if errors.Is(err, ErrNotAuthenticated) {
		return nil
	}
	if err != nil {
		return err
	}
	err = keyring.Delete(keyringService, vaultKeyringUser(state.ServerURL))
	if errors.Is(err, keyring.ErrNotFound) {
		return nil
	}
	return err
}

// writeState atomically writes state as pretty JSON with 0600 permissions.
func writeState(path string, state diskState) error {
	data, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return err
	}

	// Write to a temp file in the same directory, then rename, so a crash never
	// leaves a half-written credential file.
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// readState reads config.json, translating a missing file into
// ErrNotAuthenticated.
func readState(path string) (diskState, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return diskState{}, ErrNotAuthenticated
		}
		return diskState{}, err
	}

	var state diskState
	if err := json.Unmarshal(data, &state); err != nil {
		return diskState{}, err
	}
	if state.ServerURL == "" {
		return diskState{}, ErrNotAuthenticated
	}
	return state, nil
}
