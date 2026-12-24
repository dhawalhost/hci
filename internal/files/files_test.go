package files_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/dhawalhost/hci/internal/files"
	"github.com/dhawalhost/hci/internal/testutil/pgtest"
)

func TestMain(m *testing.M) {
	code := m.Run()
	pgtest.Stop()
	os.Exit(code)
}

const a, b = "01J00000000000000000000A01", "01J00000000000000000000B01"

func get(s files.Store, address, ranged string) *httptest.ResponseRecorder {
	mux := http.NewServeMux()
	mux.Handle("GET /files/{id}/{name}", s)
	r := httptest.NewRequest("GET", address, nil)
	if ranged != "" {
		r.Header.Set("Range", ranged)
	}
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	return w
}

// bucket is a stand-in for S3 that keeps objects in memory.
func bucket(t *testing.T) (*files.Bucket, map[string][]byte) {
	kept, mu := map[string][]byte{}, sync.Mutex{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 Credential=k/") {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		data, ok := kept[r.URL.Path]
		switch r.Method {
		case http.MethodPut:
			kept[r.URL.Path], _ = io.ReadAll(r.Body)
		case http.MethodDelete:
			delete(kept, r.URL.Path)
			w.WriteHeader(http.StatusNoContent)
		default:
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			if from, some := strings.CutPrefix(r.Header.Get("Range"), "bytes="); some {
				n, _ := strconv.Atoi(strings.TrimSuffix(from, "-"))
				w.WriteHeader(http.StatusPartialContent)
				data = data[n:]
			}
			_, _ = w.Write(data)
		}
	}))
	t.Cleanup(srv.Close)
	return &files.Bucket{Endpoint: srv.URL, Name: "b", Region: "auto", KeyID: "k", Secret: "s", HTTP: srv.Client()}, kept
}

func TestStore(t *testing.T) {
	ctx := context.Background()
	db := pgtest.New(t)
	db.Workspace(t, a, "a")
	db.Workspace(t, b, "b")
	data := make([]byte, 2<<20+12345) // more than two pieces
	for i := range data {
		data[i] = byte(i * 7 / 3)
	}
	far, kept := bucket(t)
	for place, s := range map[string]files.Store{
		"database": {Pool: db.Runtime.Pool, WorkspaceID: a},
		"bucket":   {Pool: db.Runtime.Pool, WorkspaceID: a, Bucket: far},
	} {
		t.Run(place, func(t *testing.T) {
			f, err := s.Add(ctx, "My talk.mp3", int64(len(data)), bytes.NewReader(data))
			if err != nil || f.Place != place || f.Kind() != "audio" || f.About() != "MP3, 2 MB" {
				t.Fatal(f, err)
			}
			w := get(s, f.Address(), "")
			if w.Code != 200 || !bytes.Equal(w.Body.Bytes(), data) || w.Header().Get("Content-Type") != "audio/mpeg" ||
				!strings.HasPrefix(w.Header().Get("Content-Disposition"), "inline") || w.Header().Get("X-Content-Type-Options") != "nosniff" {
				t.Error("whole", w.Code, w.Body.Len(), w.Header())
			}
			// Across the border between two pieces, and the end, as a player asks.
			for ranged, want := range map[string][]byte{"bytes=1048570-1048585": data[1048570:1048586], "bytes=-10": data[len(data)-10:], "bytes=2097152-": data[2097152:]} {
				if w := get(s, f.Address(), ranged); w.Code != 206 || !bytes.Equal(w.Body.Bytes(), want) {
					t.Error(ranged, w.Code, w.Body.Len())
				}
			}
			other := s
			other.WorkspaceID = b
			if w := get(other, f.Address(), ""); w.Code != 404 {
				t.Error("another workspace can read it", w.Code)
			}
			if err := s.Remove(ctx, f.ID); err != nil {
				t.Fatal(err)
			}
			if w := get(s, f.Address(), ""); w.Code != 404 {
				t.Error("still there", w.Code)
			}
		})
	}
	if len(kept) != 0 {
		t.Error("left in the bucket", len(kept))
	}

	s := files.Store{Pool: db.Runtime.Pool, WorkspaceID: a}
	page, err := s.Add(ctx, "evil.html", 25, strings.NewReader("<script>alert(1)</script>"))
	if err != nil {
		t.Fatal(err)
	}
	if h := get(s, page.Address(), "").Header(); h.Get("Content-Type") != "application/octet-stream" || !strings.HasPrefix(h.Get("Content-Disposition"), "attachment") {
		t.Error("a page must only be downloaded", h)
	}
	// An upload that stops half way leaves nothing behind.
	if _, err := s.Add(ctx, "cut.zip", 3<<20, bytes.NewReader(data)); !errors.Is(err, files.ErrCut) {
		t.Error("cut", err)
	}
	if _, err := s.Add(ctx, "big.zip", files.MaxInDatabase+1, nil); !errors.Is(err, files.ErrTooLarge) {
		t.Error("large", err)
	}
	if list, err := s.List(ctx); err != nil || len(list) != 1 {
		t.Error("list", list, err)
	}
	if n, err := s.Used(ctx); err != nil || n != 25 {
		t.Error("used", n, err)
	}
	var read, write bool
	if err := db.Owner.QueryRow(ctx, `SELECT has_table_privilege('hci_blog','file_parts','SELECT') AND has_table_privilege('hci_blog','files','SELECT'),
		has_table_privilege('hci_blog','files','INSERT, UPDATE, DELETE') OR has_table_privilege('hci_blog','file_parts','INSERT, UPDATE, DELETE')`).Scan(&read, &write); err != nil || !read || write {
		t.Error("blog role", read, write, err)
	}
}
