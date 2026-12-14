package webdavfs

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MalteKiefer/ledgerline-cli/internal/api"
	"github.com/MalteKiefer/ledgerline-cli/internal/crypto"
	"github.com/MalteKiefer/ledgerline-cli/internal/shard"
)

func TestEncryptedMount(t *testing.T) {
	vk := make([]byte, 32)
	blobs := map[string][]byte{}
	seal := func(id string, plain []byte) string {
		blob, key, err := crypto.EncryptContent(plain, vk)
		if err != nil {
			t.Fatal(err)
		}
		blobs[id] = blob
		return key
	}
	const plaintext = "private content"
	key := seal("content", []byte(plaintext))
	folders := []byte(`[{"id":"folder","name":"Documents"}]`)
	records, err := shard.Canonical([]map[string]any{
		{"id": "abc", "folder": "folder", "name": "secret.txt", "size": len(plaintext), "blob": "content", "encFileKey": key},
		{"id": "def", "name": "deleted.txt", "trashed": true, "blob": "content", "encFileKey": key},
	})
	if err != nil {
		t.Fatal(err)
	}
	root, err := json.Marshal(map[string]any{
		"v": 3, "foldersRef": "folders", "foldersKey": seal("folders", folders), "foldersHash": fmt.Sprintf("%x", sha256.Sum256(folders)),
		"shards": []shard.Descriptor{{Ref: "records", Key: seal("records", records), Count: 2, Hash: fmt.Sprintf("%x", sha256.Sum256(records))}},
	})
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := crypto.SealRoot("shard/files", root, vk)
	if err != nil {
		t.Fatal(err)
	}
	var downloads atomic.Int32
	var revoked, corrupt atomic.Bool
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || strings.Contains(r.URL.String(), "secret") {
			t.Error("unexpected method or private filename")
			w.WriteHeader(400)
			return
		}
		if revoked.Load() {
			w.WriteHeader(401)
			return
		}
		if r.URL.Path == "/api/v1/files/store" {
			json.NewEncoder(w).Encode(map[string]any{"ciphertext": manifest, "version": 1})
			return
		}
		id := strings.TrimPrefix(r.URL.Path, "/api/v1/files/raw/")
		if id == "content" {
			downloads.Add(1)
			if corrupt.Load() {
				w.Write([]byte("bad"))
				return
			}
		}
		w.Write(blobs[id])
	}))
	defer remote.Close()
	client, err := api.New(remote.URL, api.WithHTTPClient(remote.Client()))
	if err != nil {
		t.Fatal(err)
	}
	h, err := New(t.Context(), client, vk, nil)
	if err != nil {
		t.Fatal(err)
	}
	call := func(method, path string, expected int) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(t.Context(), method, path, nil)
		if method == "PROPFIND" {
			req.Header.Set("Depth", "1")
		}
		if method == "GET" {
			req.Header.Set("Range", "bytes=0-6")
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != expected {
			t.Fatalf("%s %s: %d want %d", method, path, w.Code, expected)
		}
		return w
	}
	const filename = "/Documents/secret.txt"
	listing := call("PROPFIND", "/Documents/", 207).Body.String()
	if !strings.Contains(listing, "secret.txt") || strings.Contains(listing, key) || strings.Contains(listing, plaintext) {
		t.Fatal("unexpected listing")
	}
	call("HEAD", filename, 200)
	call("GET", "/deleted.txt", 404)
	if downloads.Load() != 0 {
		t.Fatal("metadata fetched file body")
	}
	if body := call("GET", filename, 206).Body.String(); body != "private" {
		t.Fatal("wrong decrypted range")
	}
	for _, method := range []string{"PUT", "DELETE", "MOVE", "COPY", "MKCOL", "PROPPATCH", "LOCK", "UNLOCK", "POST"} {
		call(method, filename, 405)
	}
	if strings.Contains(call("OPTIONS", "/", 200).Header().Get("Allow"), "PUT") {
		t.Fatal("advertised writes")
	}
	corrupt.Store(true)
	call("GET", filename, 502)
	revoked.Store(true)
	h.(*mount).expires = time.Time{}
	call("PROPFIND", "/", 502)
}
