package crypto

import (
	"strings"
	"testing"
)

func TestScopedManifestRejectsOtherDestinations(t *testing.T) {
	key := rep(0x11, KeyBytes)
	manifest, err := SealRoot("shard/notes", []byte(`{"v":3,"shards":[]}`), key)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := OpenManifest(manifest, key)
	if err != nil || strings.TrimSpace(string(raw)) != `{"data":{"shards":[],"v":3},"scope":"shard/notes"}` {
		t.Fatal("unexpected envelope", err)
	}
	if _, err := OpenRoot("shard/notes", manifest, key); err != nil {
		t.Fatal(err)
	}
	for _, wrong := range []string{"module/notes", "shard/gallery", ""} {
		if _, err := OpenRoot(wrong, manifest, key); err == nil {
			t.Fatal("accepted scope", wrong)
		}
	}
	for _, invalid := range []string{`{"v":3}`, `{"scope":"shard/notes","data":[]}`, `{"scope":"shard/notes","data":null}`} {
		sealed, err := SealManifest([]byte(invalid), key)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := OpenRoot("shard/notes", sealed, key); err == nil {
			t.Fatal("accepted malformed envelope")
		}
	}
	if _, err := OpenManifest(strings.Replace(manifest, `"suite":1,`, "", 1), key); err == nil {
		t.Fatal("accepted missing suite")
	}
}

func TestRejectExcessTrailingCiphertext(t *testing.T) {
	key := rep(0x32, KeyBytes)
	blob, wrapped, err := EncryptContent([]byte("payload"), key)
	if err != nil {
		t.Fatal(err)
	}
	padded, err := PadBlob(blob)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := DecryptContent(padded, wrapped, key); err != nil {
		t.Fatal(err)
	}
	if _, err := DecryptContent(append(padded, 1), wrapped, key); err == nil {
		t.Fatal("accepted invalid trailer")
	}
}
