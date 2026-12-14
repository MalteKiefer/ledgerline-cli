package shard

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"

	"github.com/MalteKiefer/ledgerline-cli/internal/canonicaljson"
)

// Descriptor authenticated by the scoped root. Keep unknown descriptor fields
// when rewriting the same bucket, just as we preserve raw record fields.
type Descriptor struct {
	Ref    string
	Key    string
	Hash   string
	Count  int
	Bucket int
	Extra  map[string]json.RawMessage
}

func (d Descriptor) MarshalJSON() ([]byte, error) {
	fields := map[string]any{"ref": d.Ref, "key": d.Key, "hash": d.Hash, "count": d.Count, "bucket": d.Bucket}
	for key, value := range d.Extra {
		if _, exists := fields[key]; !exists {
			fields[key] = value
		}
	}
	return json.Marshal(fields)
}

func (d *Descriptor) UnmarshalJSON(raw []byte) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	for key, dst := range map[string]any{"ref": &d.Ref, "key": &d.Key, "hash": &d.Hash, "count": &d.Count, "bucket": &d.Bucket} {
		if string(fields[key]) == "null" || json.Unmarshal(fields[key], dst) != nil {
			return errors.New("invalid shard descriptor")
		}
		delete(fields, key)
	}
	d.Extra = fields
	return nil
}

// ParseRoot refuses malformed roots instead of converting them into empty stores.
func ParseRoot(root map[string]json.RawMessage) ([]Descriptor, int, error) {
	var bits int
	var descriptors []Descriptor
	if string(root["v"]) != "3" || (root["suite"] != nil && string(root["suite"]) != "1") ||
		(root["shardBits"] != nil && (string(root["shardBits"]) == "null" || json.Unmarshal(root["shardBits"], &bits) != nil)) ||
		bits < 0 || bits > 32 || json.Unmarshal(root["shards"], &descriptors) != nil || descriptors == nil {
		return nil, 0, errors.New("invalid sealed shard root")
	}
	seen := make(map[int]bool)
	refs := make(map[string]bool)
	for _, d := range descriptors {
		if d.Bucket < 0 || uint64(d.Bucket) >= 1<<uint(bits) || seen[d.Bucket] || d.Count < 0 || d.Ref == "" || refs[d.Ref] || d.Key == "" || len(d.Hash) != 64 {
			return nil, 0, errors.New("invalid sealed shard descriptor")
		}
		seen[d.Bucket], refs[d.Ref] = true, true
	}
	return descriptors, bits, nil
}

// Canonical encodes records without converting their raw integer fields to float64.
func Canonical(records any) ([]byte, error) {
	raw, err := json.Marshal(records)
	if err != nil {
		return nil, err
	}
	return canonicaljson.CanonicalizeAllowFloat(raw)
}

// Verify checks canonical plaintext against the hash inside the encrypted root.
// The ciphertext may come from the network or a local cache.
func Verify(raw []byte, hash string) ([]json.RawMessage, error) {
	canonical, err := canonicaljson.CanonicalizeAllowFloat(raw)
	if err != nil {
		return nil, err
	}
	digest := sha256.Sum256(canonical)
	if hex.EncodeToString(digest[:]) != hash {
		return nil, errors.New("sealed collection hash mismatch")
	}
	var records []json.RawMessage
	if json.Unmarshal(raw, &records) != nil || records == nil {
		return nil, errors.New("invalid sealed collection")
	}
	return records, nil
}

func (d Descriptor) Records(raw []byte, bits int) ([]json.RawMessage, error) {
	records, err := Verify(raw, d.Hash)
	if err != nil {
		return nil, err
	}
	if len(records) != d.Count {
		return nil, errors.New("shard count mismatch")
	}
	seen := make(map[string]bool, len(records))
	for _, record := range records {
		var item struct {
			ID string `json:"id"`
		}
		if json.Unmarshal(record, &item) != nil || item.ID == "" || seen[item.ID] || BucketOf(item.ID, bits) != d.Bucket {
			return nil, errors.New("invalid shard record")
		}
		seen[item.ID] = true
	}
	return records, nil
}
