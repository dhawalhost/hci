package media_test

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/dhawalhost/hci/internal/media"
	"github.com/dhawalhost/hci/internal/testutil/pgtest"
)

func TestMain(m *testing.M) {
	code := m.Run()
	pgtest.Stop()
	os.Exit(code)
}

func TestStorePerWorkspaceAndBlogRole(t *testing.T) {
	ctx := context.Background()
	db := pgtest.New(t)
	const a, b = "01J00000000000000000000A01", "01J00000000000000000000B01"
	db.Workspace(t, a, "a")
	db.Workspace(t, b, "b")
	var img bytes.Buffer
	if err := png.Encode(&img, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	store := media.Store{Pool: db.Runtime.Pool, WorkspaceID: a}
	address, err := store.Save(ctx, img.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	if again, err := store.Save(ctx, img.Bytes()); err != nil || again != address {
		t.Fatal("same picture must keep one address", again, err)
	}
	get := func(s media.Store, path string) int {
		mux := http.NewServeMux()
		mux.Handle("GET /media/{name}", s)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		return w.Code
	}
	w := httptest.NewRecorder()
	again := httptest.NewRequest("GET", address, nil)
	again.SetPathValue("name", address[len(media.Prefix):])
	store.ServeHTTP(w, again)
	if c := w.Header().Get("Cache-Control"); c != "public, max-age=86400" { // a deleted picture must not stay for a year
		t.Error("cache", c)
	}
	again.Header.Set("If-None-Match", w.Header().Get("ETag"))
	w = httptest.NewRecorder()
	if store.ServeHTTP(w, again); w.Code != 304 || w.Body.Len() != 0 {
		t.Error("sent again", w.Code, w.Body.Len())
	}
	if got := get(store, address); got != 200 {
		t.Fatal("not served", got)
	}
	other := media.Store{Pool: db.Runtime.Pool, WorkspaceID: b}
	if got := get(other, address); got != 404 {
		t.Fatal("another workspace can read it", got)
	}
	if err := other.Remove(ctx, address[len(media.Prefix):]); !errors.Is(err, media.ErrNotFound) {
		t.Fatal("another workspace can delete it", err)
	}
	if err := store.Remove(ctx, address[len(media.Prefix):]); err != nil || get(store, address) != 404 {
		t.Fatal("not deleted", err)
	}
	var read, write bool
	if err := db.Owner.QueryRow(ctx, `SELECT has_table_privilege('hci_blog','media','SELECT'),
		has_table_privilege('hci_blog','media','INSERT, UPDATE, DELETE')`).Scan(&read, &write); err != nil || !read || write {
		t.Fatal("blog role", read, write, err)
	}
}
