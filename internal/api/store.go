package api

import (
	"context"
	"net/http"
)

// ModuleStore fetches a single module's sealed store row (Store v3 split: each
// module — notes, todos, bookmarks, contacts, invoices, passwords, health,
// sharing — has its own opaque row at /store/{module}) and its version.
func (c *Client) ModuleStore(ctx context.Context, module string) (SealedStore, error) {
	var out SealedStore
	if err := c.request(ctx, "GET", "/api/v1/store/"+module, nil, &out); err != nil {
		return SealedStore{}, err
	}
	return out, nil
}

// SaveModuleStore writes a module's sealed row at the expected version. A 409
// becomes ErrVersionConflict so the caller reloads, re-applies and retries; the
// new server version is returned on success.
func (c *Client) SaveModuleStore(ctx context.Context, module, ciphertext string, version int64) (int64, error) {
	body := map[string]any{"ciphertext": ciphertext, "version": version}
	var out struct {
		Version int64 `json:"version"`
	}
	if err := c.request(ctx, "PUT", "/api/v1/store/"+module, body, &out); err != nil {
		if Status(err) == http.StatusConflict {
			return 0, ErrVersionConflict
		}
		return 0, err
	}
	return out.Version, nil
}

// ShardedStore fetches a module's sealed sharded-store root (Store v3: each
// sharded module — files, gallery, notes, contacts, passwords, invoices — has its
// own root at /{module}/store) and its version. FilesStore/GalleryStore are the
// module-specific wrappers; other modules use this directly.
func (c *Client) ShardedStore(ctx context.Context, module string) (SealedStore, error) {
	var out SealedStore
	if err := c.request(ctx, "GET", "/api/v1/"+module+"/store", nil, &out); err != nil {
		return SealedStore{}, err
	}
	return out, nil
}

// SaveShardedStore exposes only ciphertext, the expected version and opaque references.
func (c *Client) SaveShardedStore(ctx context.Context, module, ciphertext string, version int64, shards []string) (int64, error) {
	if shards == nil {
		shards = []string{}
	}
	body := map[string]any{"ciphertext": ciphertext, "version": version, "shards": shards}
	var out struct {
		Version int64 `json:"version"`
	}
	if err := c.request(ctx, "PUT", "/api/v1/"+module+"/store", body, &out); err != nil {
		if Status(err) == http.StatusConflict {
			return 0, ErrVersionConflict
		}
		if isMissingShard(err) {
			return 0, ErrMissingShard
		}
		return 0, err
	}
	return out.Version, nil
}

// UploadModuleBlob uploads an opaque (encrypted + padded) blob to a sharded
// module's blob endpoint and returns the server-assigned id. Shared by every
// sharded module (same contract as gallery/files).
func (c *Client) UploadModuleBlob(ctx context.Context, module string, data []byte) (string, error) {
	return c.uploadBlob(ctx, "/api/v1/"+module+"/upload", data)
}

// GetModuleBlob downloads a sharded module blob's raw (still-encrypted) bytes.
func (c *Client) GetModuleBlob(ctx context.Context, module, id string) ([]byte, error) {
	return c.getBlob(ctx, "/api/v1/"+module+"/raw/"+id)
}

// GetModuleBlobsBatch fetches many of a module's blobs in one round-trip.
func (c *Client) GetModuleBlobsBatch(ctx context.Context, module string, ids []string) (map[string][]byte, error) {
	return c.getBlobsBatch(ctx, "/api/v1/"+module+"/raw-batch", ids)
}

// FilesStore fetches the sealed Files sharded-store root (Store v3: Files has its
// own sharded store at /files/store, like the gallery) and its version.
func (c *Client) FilesStore(ctx context.Context) (SealedStore, error) {
	var out SealedStore
	if err := c.request(ctx, "GET", "/api/v1/files/store", nil, &out); err != nil {
		return SealedStore{}, err
	}
	return out, nil
}

// SaveFilesStore writes the sealed root and its live shard references.
func (c *Client) SaveFilesStore(ctx context.Context, ciphertext string, version int64, shards []string) (int64, error) {
	return c.SaveShardedStore(ctx, "files", ciphertext, version, shards)
}
