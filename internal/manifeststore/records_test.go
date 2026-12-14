package manifeststore

import (
	"encoding/json"
	"testing"
)

func TestProfileUpdateRetainsUnknownFieldsOnRebase(t *testing.T) {
	store := New(nil, nil, "health", "health")
	store.SetRawKey("healthProfile", json.RawMessage(`{"units":{"weight":"kg"},"heightCm":null}`))
	store.manifest = map[string]json.RawMessage{"healthProfile": []byte(`{"future":9007199254740993,"units":{"new":"keep","weight":"lb"}}`)}
	got := store.RawKey("healthProfile")
	want := `{"future":9007199254740993,"heightCm":null,"units":{"new":"keep","weight":"kg"}}`
	if string(got) != want {
		t.Fatalf("profile update lost data: %s", got)
	}
}
