package media_test

import (
	"bytes"
	"context"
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
	if got := get(store, address); got != 200 {
		t.Fatal("not served", got)
	}
	other := media.Store{Pool: db.Runtime.Pool, WorkspaceID: b}
	if got := get(other, address); got != 404 {
		t.Fatal("another workspace can read it", got)
	}
	var read, write bool
	if err := db.Owner.QueryRow(ctx, `SELECT has_table_privilege('hci_blog','media','SELECT'),
		has_table_privilege('hci_blog','media','INSERT, UPDATE, DELETE')`).Scan(&read, &write); err != nil || !read || write {
		t.Fatal("blog role", read, write, err)
	}
}
