package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
)

func TestMultipartBlob(t *testing.T) {
	for _, mode := range []string{"success", "badReceipt", "busyInit"} {
		t.Run(mode, func(t *testing.T) {
			data := bytes.Repeat([]byte{0x42}, partLimit+7)
			var calls []string
			var received bytes.Buffer
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				const prefix = "/api/v1/files/upload/"
				calls = append(calls, r.URL.Path)
				switch r.URL.Path {
				case prefix + "init":
					if mode == "busyInit" {
						w.WriteHeader(503)
						return
					}
					var input map[string]int
					if json.NewDecoder(r.Body).Decode(&input) != nil || len(input) != 1 || input["size"] != len(data) {
						t.Error("wrong init")
					}
					fmt.Fprintf(w, `{"token":"session","id":"opaque","partSize":%d}`, partLimit)
				case prefix + "part":
					f, h, err := r.FormFile("chunk")
					if err != nil {
						t.Error(err)
						return
					}
					defer f.Close()
					if h.Filename != "chunk" || r.FormValue("token") != "session" {
						t.Error("wrong headers")
					}
					part := received.Len()/partLimit + 1
					if r.FormValue("part") != strconv.Itoa(part) {
						t.Error("wrong order")
					}
					if _, err = io.Copy(&received, f); err != nil {
						t.Error(err)
					}
					if mode == "badReceipt" {
						part++
					}
					fmt.Fprintf(w, `{"part":%d,"etag":"abc"}`, part)
				case prefix + "complete":
					var in struct {
						Token string
						Parts []partReceipt
					}
					if json.NewDecoder(r.Body).Decode(&in) != nil || in.Token != "session" || len(in.Parts) != 2 || in.Parts[1].ETag != "abc" {
						t.Error("invalid completion")
					}
					fmt.Fprint(w, `{"id":"opaque"}`)
				case prefix + "abort":
					fmt.Fprint(w, "{}")
				default:
					t.Errorf("unexpected %s", r.URL.Path)
				}
			}))
			defer srv.Close()
			id, err := testClient(t, srv).UploadFileBlob(context.Background(), data)
			srv.Close()
			switch mode {
			case "success":
				if err != nil || id != "opaque" || !bytes.Equal(received.Bytes(), data) || len(calls) != 4 {
					t.Fatalf("upload: %v %v", calls, err)
				}
			case "badReceipt":
				if err == nil || len(calls) != 3 || calls[2] != "/api/v1/files/upload/abort" {
					t.Fatalf("abort: %v", calls)
				}
			case "busyInit":
				if Status(err) != 503 || len(calls) != 1 {
					t.Fatalf("replayed init: %v", calls)
				}
			}
		})
	}
}
