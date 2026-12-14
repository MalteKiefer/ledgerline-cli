package cmd

import (
	"crypto/sha256"
	"os"
	"path/filepath"
	"testing"
)

func TestVerifiedGalleryDeletion(t *testing.T) {
	path := filepath.Join(t.TempDir(), "photo.jpg")
	file := verifiedGalleryFile{path, sha256.Sum256([]byte("verified"))}
	if err := os.WriteFile(path, []byte("modified"), 0600); err != nil {
		t.Fatal(err)
	}
	if file.remove() == nil {
		t.Fatal("modified original removed")
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != "modified" {
		t.Fatal("local change lost")
	}
	if err := os.WriteFile(path, []byte("verified"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := file.remove(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("verified original still present")
	}
}

func TestGalleryPrivateTemp(t *testing.T) {
	dir := t.TempDir()
	dest := filepath.Join(dir, "image.jpg")
	if err := os.WriteFile(dest+".part", []byte("existing"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := writeAtomic(dest, []byte("verified")); err != nil {
		t.Fatal(err)
	}
	if err := writePrivateTemp(dest, []byte("bad"), func(path string) error {
		if path == dest || path == dest+".part" {
			t.Fatal("predictable staging file")
		}
		return os.ErrInvalid
	}); err == nil {
		t.Fatal("patch failure ignored")
	}
	for path, want := range map[string]string{dest: "verified", dest + ".part": "existing"} {
		data, err := os.ReadFile(path)
		if err != nil || string(data) != want {
			t.Fatal("existing data was lost")
		}
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 2 {
		t.Fatal("temporary file left behind")
	}
}
