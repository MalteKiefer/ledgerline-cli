package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"
)

// uploadTimeout bounds a single blob transfer; media can be large.
const uploadTimeout = 5 * time.Minute

// ErrVersionConflict is returned by SaveGalleryStore when the server's manifest
// version has moved on and the caller must reload, re-apply and retry.
var ErrVersionConflict = fmt.Errorf("gallery store version conflict")

// ErrMissingShard is returned when the server rejects a store PUT (422
// missing_shard) because the new root references a blob with no ledger row — i.e.
// a shard upload never durably landed. The write is refused to prevent persisting
// a root that dangles at a missing shard (the sharded-store data-loss failure
// mode). The caller must NOT drop the ref; retry after the upload settles.
var ErrMissingShard = fmt.Errorf("store rejected: root references a shard with no stored blob (missing_shard)")

// isMissingShard reports whether an APIError carries the missing_shard code.
func isMissingShard(err error) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && apiErr.Code == "missing_shard"
}

// SealedStore is the opaque manifest envelope: ciphertext plus a monotonic
// version for optimistic concurrency.
type SealedStore struct {
	Ciphertext string `json:"ciphertext"`
	Version    int64  `json:"version"`
}

// GalleryStore fetches the sealed gallery manifest and its version.
func (c *Client) GalleryStore(ctx context.Context) (SealedStore, error) {
	var out SealedStore
	if err := c.request(ctx, "GET", "/api/v1/gallery/store", nil, &out); err != nil {
		return SealedStore{}, err
	}
	return out, nil
}

// SaveGalleryStore writes the sealed root and its live shard references.
func (c *Client) SaveGalleryStore(ctx context.Context, ciphertext string, version int64, shards []string) (int64, error) {
	return c.SaveShardedStore(ctx, "gallery", ciphertext, version, shards)
}

// UploadGalleryBlob uploads opaque blob bytes (already encrypted + padded) and
// returns the server-assigned blob id.
func (c *Client) UploadGalleryBlob(ctx context.Context, data []byte) (string, error) {
	return c.uploadBlob(ctx, "/api/v1/gallery/upload", data)
}

// GetGalleryBlob downloads an opaque blob's bytes (still encrypted).
func (c *Client) GetGalleryBlob(ctx context.Context, id string) ([]byte, error) {
	return c.getBlob(ctx, "/api/v1/gallery/raw/"+id)
}

// ProcessFace is one detected face in a ProcessResult.
type ProcessFace struct {
	Score     float64   `json:"score"`
	Box       []float64 `json:"box"`
	Embedding []float64 `json:"embedding"`
	Crop      string    `json:"crop"` // base64 JPEG, may be empty
}

// ProcessExif is the extracted EXIF subset.
type ProcessExif struct {
	TakenAt string   `json:"taken_at"`
	Lat     *float64 `json:"lat"`
	Lon     *float64 `json:"lon"`
	Camera  *string  `json:"camera"`
}

// ProcessResult is local processing output. Binary
// derivations (thumb/medium/motion, face crops) are base64-encoded.
type ProcessResult struct {
	MediaType string   `json:"media_type"`
	Width     int      `json:"width"`
	Height    int      `json:"height"`
	Duration  *float64 `json:"duration"`
	ContentID *string  `json:"content_id"`
	// Model identifies the local embedding model, if used.
	Model     string          `json:"model"`
	Exif      ProcessExif     `json:"exif"`
	Place     json.RawMessage `json:"place"`
	Embedding json.RawMessage `json:"embedding"`
	Phash     json.RawMessage `json:"phash"`
	Faces     []ProcessFace   `json:"faces"`
	Thumb     string          `json:"thumb"`  // base64 JPEG
	Medium    string          `json:"medium"` // base64 JPEG
	Motion    string          `json:"motion"` // base64 video, may be empty
}

// do runs a request (built by newReq, so its body can be replayed on a retry)
// through the shared 429/503 backoff and decodes a 2xx JSON body into out.
func (c *Client) do(ctx context.Context, newReq func() (*http.Request, error), out any) error {
	resp, err := c.retriableDo(ctx, newReq)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return readJSON(resp, out, 64<<20)
}
