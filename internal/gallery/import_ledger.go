package gallery

import (
	"bufio"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/MalteKiefer/ledgerline-cli/internal/config"
	"github.com/MalteKiefer/ledgerline-cli/internal/crypto"
)

// ImportLedger stores one sealed line per asset, scoped to this vault
// and Immich source. A different vault must start a separate import.
type ImportLedger struct {
	path string
	key  []byte

	mu   sync.Mutex
	seen map[string]bool
	f    *os.File
}

// ledgerEntry is one line of the ledger: an imported asset and where it landed.
type ledgerEntry struct {
	AssetID    string `json:"assetId"`
	Checksum   string `json:"checksum,omitempty"`
	RecordID   string `json:"recordId,omitempty"`
	ImportedAt string `json:"importedAt"` // RFC3339 UTC
}

// OpenImportLedger loads authenticated local checkpoints. The ledger key
// and filename are distinct, domain separated derivatives of the vault key.
func OpenImportLedger(baseURL string, vk []byte) (*ImportLedger, error) {
	if len(vk) != crypto.KeyBytes {
		return nil, errors.New("missing import vault key")
	}
	derive := func(purpose string) []byte {
		mac := hmac.New(sha256.New, vk)
		mac.Write([]byte("ledgerline/immich/v1/" + purpose + "\x00" + baseURL))
		return mac.Sum(nil)
	}
	base, err := config.Dir()
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(base, "immich-import")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}

	sum := derive("filename")
	path := filepath.Join(dir, hex.EncodeToString(sum[:16])+".jsonl")

	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	f, err := root.OpenFile(filepath.Base(path), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}

	l := &ImportLedger{path: path, key: derive("entries"), seen: make(map[string]bool), f: f}
	if err := l.load(); err != nil {
		_ = f.Close()
		return nil, err
	}
	return l, nil
}

// Discard only an incomplete final append. A corrupt completed record fails
// closed rather than silently skipping or reimporting the remainder.
func (l *ImportLedger) load() error {
	r := bufio.NewReader(l.f)
	var offset int64
	for {
		line, err := r.ReadSlice('\n')
		if errors.Is(err, io.EOF) {
			if len(line) > 0 {
				if err := l.f.Truncate(offset); err != nil {
					return err
				}
			}
			_, err = l.f.Seek(0, io.SeekEnd)
			return err
		}
		if err != nil {
			return err
		}
		sealed, err := crypto.ParseSealed(string(line))
		if err != nil {
			return errors.New("invalid import checkpoint")
		}
		plain, err := crypto.Open(sealed, l.key)
		if err != nil {
			return errors.New("invalid import checkpoint")
		}
		var e ledgerEntry
		if json.Unmarshal(plain, &e) != nil || e.AssetID == "" {
			return errors.New("invalid import checkpoint")
		}
		l.seen[e.AssetID] = true
		offset += int64(len(line))
	}
}

// Has reports whether assetID has already been imported. Concurrency-safe.
func (l *ImportLedger) Has(assetID string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.seen[assetID]
}

// Mark records assetID as imported (with its checksum and the resulting
// Ledgerline record id) by appending one line and flushing it to disk, then
// updates the in-memory set. Concurrency-safe. A re-mark of an id already seen
// is a no-op. The append+fsync makes the ledger crash-consistent per batch.
func (l *ImportLedger) Mark(assetID, checksum, recordID string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.f == nil {
		return errors.New("import ledger is closed")
	}
	if l.seen[assetID] {
		return nil
	}

	line, err := json.Marshal(ledgerEntry{
		AssetID:    assetID,
		Checksum:   checksum,
		RecordID:   recordID,
		ImportedAt: time.Now().UTC().Format(time.RFC3339),
	})
	if err != nil {
		return err
	}
	sealed, err := crypto.Seal(line, l.key)
	if err != nil {
		return err
	}
	line, err = json.Marshal(sealed)
	if err != nil {
		return err
	}
	line = append(line, '\n')
	if len(line) > 4096 {
		return errors.New("import checkpoint too large")
	}

	if _, err := l.f.Write(line); err != nil {
		return err
	}
	if err := l.f.Sync(); err != nil {
		return err
	}
	l.seen[assetID] = true
	return nil
}

// Close flushes and closes the underlying file. It is safe to call more than
// once. After Close, Has still answers from the loaded set but Mark fails.
func (l *ImportLedger) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.f == nil {
		return nil
	}
	clear(l.key)
	err := l.f.Close()
	l.f = nil
	return err
}
