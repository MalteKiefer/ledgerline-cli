package gallery

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/jpeg"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"slices"
	"testing"

	"github.com/MalteKiefer/ledgerline-cli/internal/crypto"
	"github.com/MalteKiefer/ledgerline-cli/internal/ml"
)

func TestLocalMetadata(t *testing.T) {
	fields := []string{"800", "600", "2026:02:08 20:50:00", "-08:00", "Apple", "Phone", "37/1, 24/1, 0/1", "N", "121/1, 54/1, 0/1", "W"}
	e := readFields(fields)
	if e.TakenAt != "2026-02-09T04:50:00Z" || e.Camera == nil || *e.Camera != "Apple Phone" || e.Lat == nil || *e.Lat != 37.4 || e.Lon == nil || *e.Lon != -121.9 {
		t.Fatalf("unexpected EXIF %+v", e)
	}
	for _, invalid := range []string{"92,00,00", "37/0,24,0", "NaN,24,0", "23,60,0", "-1,2,3", "8,0"} {
		fields[6] = invalid
		e = readFields(fields)
		if e.Lat != nil || e.Lon != nil {
			t.Fatalf("invalid coordinates accepted %s", invalid)
		}
	}
}

func TestLocalPreviewNoExternalCodec(t *testing.T) {
	t.Setenv("PATH", "")
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewRGBA(image.Rect(0, 0, 1800, 900))); err != nil {
		t.Fatal(err)
	}
	d := renderLocal(context.Background(), b.Bytes())
	for width, s := range map[int]string{400: d.Thumb, 1600: d.Medium} {
		blob, err := base64.StdEncoding.DecodeString(s)
		if err != nil {
			t.Fatal(err)
		}
		cfg, err := jpeg.DecodeConfig(bytes.NewReader(blob))
		if err != nil || cfg.Width != width || cfg.Height != width/2 {
			t.Fatalf("invalid preview %v %v", cfg, err)
		}
	}
	if string(d.Phash) != "\"0\"" {
		t.Fatalf("unexpected hash %s", d.Phash)
	}
	if renderLocal(context.Background(), []byte("bad!ftypheic")).Thumb != "" {
		t.Fatal("bad HEIC should be deferred")
	}
}

func TestLocalHEIC(t *testing.T) {
	if _, err := exec.LookPath("magick"); err != nil {
		t.Skip("requires ImageMagick")
	}
	b, err := exec.CommandContext(t.Context(), "magick", "-size", "24x32", "xc:red", "heic:-").Output()
	if err != nil {
		t.Skip("ImageMagick lacks HEIC encoder")
	}
	d := renderLocal(t.Context(), b)
	if d.Width != 24 || d.Height != 32 || d.Thumb == "" || d.Medium == "" {
		t.Fatal("HEIC previews missing")
	}
}

func TestLocalFaceMetadataStaysEncrypted(t *testing.T) {
	const fileName = "private-photo.png"
	const model = "immich:buffalo_l"
	server := newMockServer(t, "test")
	client := server.client(t)
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/predict" || r.Header.Get("Authorization") != "" {
			t.Error("unexpected local ML request")
		}
		file, header, err := r.FormFile("image")
		if err != nil {
			t.Error(err)
			w.WriteHeader(400)
			return
		}
		defer file.Close()
		if _, err := jpeg.Decode(file); err != nil || header.Filename != "image.jpg" {
			t.Error("expected a generic JPEG preview")
		}
		io.WriteString(w, `{"clip":[0.2,0.3],"facial-recognition":[{"boundingBox":{"x1":10,"y1":20,"x2":50,"y2":80},"score":0.95,"embedding":[1,2,3]}]}`)
	}))
	defer service.Close()
	analyzer, err := ml.NewImmich(service.URL, "clip", "buffalo_l", 0.7)
	if err != nil {
		t.Fatal(err)
	}
	up := NewUploader(client, NewStore(client, server.vk), server.vk, true, analyzer)
	var input bytes.Buffer
	if err := png.Encode(&input, image.NewRGBA(image.Rect(0, 0, 100, 100))); err != nil {
		t.Fatal(err)
	}
	_, record, err := up.Upload(t.Context(), Item{StillPath: fileName}, input.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	if record.HasFaces == nil || *record.HasFaces != 1 || len(record.FaceCropRefs) != 1 {
		t.Fatal("missing face")
	}
	server.mu.Lock()
	defer server.mu.Unlock()
	if server.processCalls != 0 {
		t.Fatal("server processing was used")
	}
	for _, blob := range server.blobs {
		if bytes.Contains(blob, input.Bytes()) || bytes.Contains(blob, []byte(fileName)) || bytes.Contains(blob, []byte(model)) {
			t.Fatal("unsealed gallery data")
		}
	}
	plain, err := crypto.DecryptContent(server.blobs[record.MetaRef], record.MetaKey, server.vk)
	if err != nil {
		t.Fatal(err)
	}
	var meta metaBlob
	if err := json.Unmarshal(plain, &meta); err != nil {
		t.Fatal(err)
	}
	if meta.FaceModel != model || len(meta.Faces) != 1 || meta.Faces[0].FaceModel != model || !slices.Equal(meta.Faces[0].Box, []float64{.1, .2, .4, .6}) {
		t.Fatal("incompatible model or box")
	}
}
