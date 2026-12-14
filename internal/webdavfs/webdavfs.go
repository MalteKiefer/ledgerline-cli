// Package webdavfs exposes the unlocked encrypted Files store as a read-only
// WebDAV tree. Only encrypted blobs enter the cache. File bodies live in memory.
package webdavfs

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"os"
	"path"
	"sort"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/webdav"

	"github.com/MalteKiefer/ledgerline-cli/internal/api"
	"github.com/MalteKiefer/ledgerline-cli/internal/blobcache"
	"github.com/MalteKiefer/ledgerline-cli/internal/files"
)

type mount struct {
	mu       sync.Mutex
	store    *files.Store
	download *files.Downloader
	nodes    tree
	expires  time.Time
	body     chan struct{}
}

// New verifies the store before the caller advertises the mount.
func New(ctx context.Context, client *api.Client, vk []byte, cache *blobcache.Cache) (http.Handler, error) {
	m := &mount{store: files.NewStore(client, vk), download: files.NewDownloader(client, vk), body: make(chan struct{}, 1)}
	m.store.SetShardCache(cache)
	if _, err := m.snapshot(ctx); err != nil {
		return nil, err
	}
	return m, nil
}

// Reuse immutable snapshots across a burst of PROPFIND/HEAD requests. Never
// fall back to stale records on a failed refresh or revoked credentials.
func (m *mount) snapshot(ctx context.Context) (tree, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if time.Now().Before(m.expires) {
		return m.nodes, nil
	}
	if err := m.store.Load(ctx); err != nil {
		return nil, err
	}
	if m.store.Degraded() {
		return nil, files.ErrDegraded
	}
	nodes, err := index(m.store)
	if err != nil {
		return nil, err
	}
	m.nodes = nodes
	m.expires = time.Now().Add(5 * time.Second)
	return nodes, nil
}

func (m *mount) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	const allow = "OPTIONS, PROPFIND, HEAD, GET"
	switch r.Method {
	case http.MethodOptions:
		w.Header().Set("DAV", "1")
		w.Header().Set("Allow", allow)
		w.Header().Set("MS-Author-Via", "DAV")
		return
	case http.MethodHead, http.MethodGet, "PROPFIND":
	default:
		w.Header().Set("Allow", allow)
		http.Error(w, "read only", http.StatusMethodNotAllowed)
		return
	}
	nodes, err := m.snapshot(r.Context())
	if err != nil {
		http.Error(w, "store unavailable", http.StatusBadGateway)
		return
	}
	if r.Method == "PROPFIND" {
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
		dav := webdav.Handler{FileSystem: nodes, LockSystem: webdav.NewMemLS()}
		dav.ServeHTTP(w, r)
		return
	}
	node := nodes[path.Clean(r.URL.Path)]
	if node == nil {
		http.NotFound(w, r)
		return
	}
	if node.IsDir() {
		http.Error(w, "directory", http.StatusMethodNotAllowed)
		return
	}
	ct, _ := node.ContentType(r.Context())
	tag, _ := node.ETag(r.Context())
	w.Header().Set("Content-Type", ct)
	w.Header().Set("ETag", tag)
	if r.Method == http.MethodHead {
		w.Header().Set("Content-Length", fmt.Sprint(node.Size()))
		return
	}
	// Downloader authenticates a whole file. Bound concurrent plaintext buffers
	// and finish authentication before sending even the first requested range.
	select {
	case m.body <- struct{}{}:
		defer func() { <-m.body }()
	case <-r.Context().Done():
		return
	}
	body, err := m.download.Fetch(r.Context(), *node.file)
	defer clear(body)
	if err != nil || int64(len(body)) != node.Size() {
		http.Error(w, "file unavailable", http.StatusBadGateway)
		return
	}
	http.ServeContent(w, r, node.name, node.modified, bytes.NewReader(body))
}

// tree implements only the metadata surface used by PROPFIND.
type tree map[string]*entry

type entry struct {
	name     string
	modified time.Time
	file     *files.FileView
	children []fs.FileInfo
}

func index(store *files.Store) (tree, error) {
	nodes := tree{"/": {name: "/"}}
	folders := files.NewTree(store)
	for _, raw := range store.Folders() {
		var folder struct{ ID, Name string }
		if json.Unmarshal(raw, &folder) != nil || folder.ID == "" {
			return nil, fs.ErrInvalid
		}
		rel := folders.FolderPath(&folder.ID)
		if rel == "" {
			continue
		}
		if !validName(folder.Name) || !fs.ValidPath(rel) || nodes["/"+rel] != nil {
			return nil, fs.ErrInvalid
		}
		nodes["/"+rel] = &entry{name: folder.Name}
	}
	for _, item := range files.List(store, "") {
		if !validName(item.View.Name) || !fs.ValidPath(item.Path) || nodes["/"+item.Path] != nil || item.View.Size < 0 {
			return nil, fs.ErrInvalid
		}
		modified, _ := time.Parse(time.RFC3339Nano, item.View.Created)
		nodes["/"+item.Path] = &entry{name: item.View.Name, file: &item.View, modified: modified}
	}
	for name, e := range nodes {
		if name == "/" {
			continue
		}
		parent := nodes[path.Dir(name)]
		if parent == nil || !parent.IsDir() {
			return nil, fs.ErrInvalid
		}
		parent.children = append(parent.children, e)
	}
	for _, e := range nodes {
		sort.Slice(e.children, func(i, j int) bool { return e.children[i].Name() < e.children[j].Name() })
	}
	return nodes, nil
}

func validName(s string) bool {
	return s != "" && s != "." && s != ".." && !strings.ContainsAny(s, "/\\\x00\r\n")
}

func (e *entry) Name() string { return e.name }
func (e *entry) Size() int64 {
	if e.file == nil {
		return 0
	}
	return e.file.Size
}
func (e *entry) IsDir() bool { return e.file == nil }
func (e *entry) Mode() fs.FileMode {
	if e.IsDir() {
		return fs.ModeDir | 0555
	}
	return 0444
}
func (e *entry) Sys() any           { return nil }
func (e *entry) ModTime() time.Time { return e.modified }
func (e *entry) ContentType(context.Context) (string, error) {
	if typ := mime.TypeByExtension(path.Ext(e.name)); typ != "" {
		return typ, nil
	}
	return "application/octet-stream", nil
}
func (e *entry) ETag(context.Context) (string, error) {
	if e.file == nil {
		return "", webdav.ErrNotImplemented
	}
	return fmt.Sprintf(`"%x"`, sha256.Sum256([]byte(e.file.Blob))), nil
}

func (t tree) Stat(_ context.Context, name string) (fs.FileInfo, error) {
	e := t[path.Clean(name)]
	if e == nil {
		return nil, fs.ErrNotExist
	}
	return e, nil
}
func (t tree) OpenFile(_ context.Context, name string, flag int, _ fs.FileMode) (webdav.File, error) {
	if flag != os.O_RDONLY {
		return nil, fs.ErrPermission
	}
	e := t[path.Clean(name)]
	if e == nil {
		return nil, fs.ErrNotExist
	}
	return &handle{entry: e, rest: e.children}, nil
}

func (tree) Mkdir(context.Context, string, fs.FileMode) error { return fs.ErrPermission }
func (tree) RemoveAll(context.Context, string) error          { return fs.ErrPermission }
func (tree) Rename(context.Context, string, string) error     { return fs.ErrPermission }

type handle struct {
	*entry
	rest []fs.FileInfo
}

func (h *handle) Close() error                   { return nil }
func (h *handle) Stat() (fs.FileInfo, error)     { return h.entry, nil }
func (h *handle) Read([]byte) (int, error)       { return 0, fs.ErrPermission }
func (h *handle) Write([]byte) (int, error)      { return 0, fs.ErrPermission }
func (h *handle) Seek(int64, int) (int64, error) { return 0, fs.ErrPermission }
func (h *handle) Readdir(n int) ([]fs.FileInfo, error) {
	if !h.IsDir() {
		return nil, fs.ErrInvalid
	}
	if n > 0 && len(h.rest) == 0 {
		return nil, io.EOF
	}
	if n <= 0 || n > len(h.rest) {
		n = len(h.rest)
	}
	out := h.rest[:n]
	h.rest = h.rest[n:]
	return out, nil
}
