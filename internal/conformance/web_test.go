package conformance

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/MalteKiefer/ledgerline-cli/internal/api"
	"github.com/MalteKiefer/ledgerline-cli/internal/crypto"
	"github.com/MalteKiefer/ledgerline-cli/internal/vault"
)

// Run against a trusted local Ledgerline checkout with its JS dependencies installed.
func TestWebInterop(t *testing.T) {
	dir := os.Getenv("LEDGERLINE_WEB_DIR")
	if dir == "" {
		t.Skip("set LEDGERLINE_WEB_DIR to run browser conformance")
	}
	if !filepath.IsAbs(dir) {
		t.Fatal("expected an absolute checkout path")
	}
	exchange := func(in any) []byte {
		data, err := json.Marshal(in)
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.CommandContext(t.Context(), "node", "testdata/web.mjs", dir)
		cmd.Stdin = bytes.NewReader(data)
		cmd.Stderr = os.Stderr
		out, err := cmd.Output()
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	const pass = "synthetic web interop test"
	var seed struct {
		Vault     json.RawMessage
		Root, Key string
		Blob      []byte
	}
	if err := json.Unmarshal(exchange(map[string]string{"password": pass}), &seed); err != nil {
		t.Fatal(err)
	}
	var status api.VaultStatus
	if err := json.Unmarshal(seed.Vault, &status); err != nil {
		t.Fatal(err)
	}
	key, err := vault.UnlockStatus(t.Context(), status, pass)
	if err != nil {
		t.Fatal(err)
	}
	defer clear(key)
	plain, err := crypto.DecryptContent(seed.Blob, seed.Key, key)
	if err != nil || string(plain) != "from browser" {
		t.Fatalf("browser blob mismatch: %v", err)
	}
	const scope = "module/todos"
	root, err := crypto.OpenRoot(scope, seed.Root, key)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(root["todos"], []byte("München")) {
		t.Fatal("missing web task")
	}
	root["todos"] = json.RawMessage(`[{"title":"Zürich"}]`)
	data, err := json.Marshal(root)
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := crypto.SealRoot(scope, data, key)
	if err != nil {
		t.Fatal(err)
	}
	blob, fileKey, err := crypto.EncryptContent([]byte("from CLI"), key)
	if err != nil {
		t.Fatal(err)
	}
	padded, err := crypto.PadBlob(blob)
	if err != nil {
		t.Fatal(err)
	}
	exchange(map[string]any{"password": pass, "vault": seed.Vault, "root": sealed, "blob": padded, "key": fileKey})
}
