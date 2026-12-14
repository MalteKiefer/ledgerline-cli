package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestNoCredentialsInBaseURL(t *testing.T) {
	for _, base := range []string{"https://user:secret@example.test", "https://example.test?auth=secret", "https://example.test#secret", "https://secret%"} {
		if _, err := New(base); err == nil || strings.Contains(err.Error(), "secret") {
			t.Fatal("credential URL accepted or echoed")
		}
	}
}

func TestNoBearerOrPairingRedirects(t *testing.T) {
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("credential sent to redirect target") }))
	defer receiver.Close()
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", receiver.URL)
		w.WriteHeader(http.StatusTemporaryRedirect)
		_, _ = w.Write([]byte(`{"message":"secret"}`))
	}))
	defer origin.Close()
	for _, options := range [][]Option{{WithToken("secret")}, {WithToken("secret"), WithHTTPClient(origin.Client())}} {
		client, err := New(origin.URL, options...)
		if err != nil {
			t.Fatal(err)
		}
		_, _, _, err = client.Me(context.Background())
		if Status(err) != http.StatusTemporaryRedirect || strings.Contains(err.Error(), "secret") {
			t.Fatal("unexpected redirect or secret in diagnostic")
		}
		if err := client.ClaimPair(context.Background(), "secret", "device"); Status(err) != http.StatusTemporaryRedirect {
			t.Fatal("pairing followed redirect")
		}
	}
}

func TestVaultBindingChangesOnRewrapOrRePair(t *testing.T) {
	first, _ := New("https://ledger.test", WithToken("first"))
	second, _ := New("https://ledger.test", WithToken("second"))
	s := VaultStatus{Configured: true, Version: 1, WrappedVaultKey: "original"}
	original := first.VaultBinding(s)
	if second.VaultBinding(s) == original {
		t.Fatal("bearer not bound")
	}
	s.Version++
	if first.VaultBinding(s) == original {
		t.Fatal("version not bound")
	}
	s.Version--
	s.WrappedVaultKey = "replacement"
	if first.VaultBinding(s) == original {
		t.Fatal("wrap not bound")
	}
}
