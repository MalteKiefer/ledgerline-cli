package shard

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"testing"
)

func TestVerifiedCanonicalRecords(t *testing.T) {
	// Strings and number rendering follow canonical-json.js and String(number).
	canonical := `[{"duration":0.000001,"id":"ff001122","nested":{"a":1e-7,"b":"<&>"}}]`
	raw := []byte(`[ { "nested":{"b":"<&>","a":1.0e-7},"id":"ff001122", "duration":1e-6} ]`)
	d := Descriptor{Ref: "blob", Key: "key", Bucket: 1, Count: 1, Hash: fmt.Sprintf("%x", sha256.Sum256([]byte(canonical)))}
	recs, err := d.Records(raw, 1)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := Canonical(recs)
	if err != nil || string(encoded) != canonical {
		t.Fatalf("roundtrip = %s (%v)", encoded, err)
	}
	if _, err := d.Records(raw, 2); err == nil {
		t.Fatal("accepted wrong bucket")
	}
	if _, err := d.Records([]byte(`[{"id":"ff001122"}]`), 1); err == nil {
		t.Fatal("accepted changed data")
	}
	d.Count++
	if _, err := d.Records(raw, 1); err == nil {
		t.Fatal("accepted wrong record count")
	}
}

func TestRejectMalformedRootsAndPreserveUnknownFields(t *testing.T) {
	root := map[string]json.RawMessage{"v": []byte("3"), "shards": []byte(`[{"ref":"blob","count":1,"bucket":0,"key":"wrapped","hash":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef","future":{"n":9007199254740993}}]`)}
	desc, _, err := ParseRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	desc[0].Ref = "replacement"
	raw, err := json.Marshal(desc)
	if err != nil {
		t.Fatal(err)
	}
	root["shards"] = raw
	next, _, err := ParseRoot(root)
	if err != nil || string(next[0].Extra["future"]) != `{"n":9007199254740993}` {
		t.Fatal("lost descriptor field", err)
	}
	for _, bad := range []string{"null", "{}", `[{"ref":"incomplete"}]`} {
		root["shards"] = []byte(bad)
		if _, _, err := ParseRoot(root); err == nil {
			t.Fatal("accepted malformed root")
		}
	}
}
