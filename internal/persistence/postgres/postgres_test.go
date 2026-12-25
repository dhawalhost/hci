package postgres_test

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/dhawalhost/hci/internal/content"
	"github.com/dhawalhost/hci/internal/identity"
	"github.com/dhawalhost/hci/internal/persistence/postgres"
	"github.com/dhawalhost/hci/internal/testutil/pgtest"
	"github.com/dhawalhost/hci/internal/uow"
	"github.com/dhawalhost/hci/migrations"
)

func TestMain(m *testing.M) {
	code := m.Run()
	pgtest.Stop()
	os.Exit(code)
}

const (
	wsA = "01J00000000000000000000A01"
	wsB = "01J00000000000000000000B01"
)

var (
	ctx = context.Background()
	now = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	ids = identity.NewGenerator(func() time.Time { return now }, newEntropy())
)

type fx struct {
	db     *pgtest.DB
	assets postgres.AssetRepo
	revs   postgres.RevisionRepo
}

func setup(t *testing.T) fx {
	t.Helper()
	db := pgtest.New(t)
	db.Workspace(t, wsA, "A")
	db.Workspace(t, wsB, "B")
	return fx{db, postgres.AssetRepo{DB: db.Runtime}, postgres.RevisionRepo{DB: db.Runtime}}
}

func doc() content.CanonicalDocument {
	return content.CanonicalDocument{SchemaVersion: 1, Metadata: content.DocumentMetadata{Title: "t"}, Blocks: []content.Block{}}
}

// seed creates an asset with an initial revision in one transaction.
func (f fx) seed(t *testing.T, ws, slug string) (content.Asset, content.Revision) {
	t.Helper()
	w := identity.MustParse(ws)
	aid, rid := ids.New(), ids.New()
	a := content.Asset{ID: aid, WorkspaceID: w, Type: "article", Title: "T", Slug: slug, Status: content.StatusDraft,
		HeadRevisionID: &rid, Version: 1, CreatedAt: now, UpdatedAt: now}
	r := content.Revision{ID: rid, WorkspaceID: w, AssetID: aid, Sequence: 1, Parents: []identity.ID{},
		SchemaVersion: 1, CanonicalizationVer: 1, Document: doc(), Original: content.OriginalRepresentation{Format: content.FormatNative},
		ContentHash: strings.Repeat("a", 64), CreatedBy: content.Actor{Type: "user", ID: "u"}, CreatedAt: now}
	if err := f.db.Runtime.WithinTransaction(ctx, func(ctx context.Context, tx uow.Tx) error {
		if err := f.assets.Create(ctx, tx, a); err != nil {
			return err
		}
		return f.revs.Create(ctx, tx, r)
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	return a, r
}

// addRevision appends a child revision (sequence n) with the given parents.
func (f fx) addRevision(t *testing.T, a content.Asset, seq int64, parents ...identity.ID) (content.Revision, error) {
	t.Helper()
	r := content.Revision{ID: ids.New(), WorkspaceID: a.WorkspaceID, AssetID: a.ID, Sequence: seq, Parents: parents,
		SchemaVersion: 1, CanonicalizationVer: 1, Document: doc(), Original: content.OriginalRepresentation{Format: content.FormatNative},
		ContentHash: strings.Repeat("b", 64), CreatedBy: content.Actor{Type: "user", ID: "u"}, CreatedAt: now}
	err := f.db.Runtime.WithinTransaction(ctx, func(ctx context.Context, tx uow.Tx) error {
		return f.revs.Create(ctx, tx, r)
	})
	return r, err
}

func pgCode(err error) string {
	var pe *pgconn.PgError
	if errors.As(err, &pe) {
		return pe.Code
	}
	return ""
}

func TestMigrateIsIdempotentAndTracksVersions(t *testing.T) {
	db := pgtest.New(t)
	done, err := postgres.Migrate(ctx, db.Owner, migrations.FS)
	if err != nil || len(done) != 0 {
		t.Fatalf("second run must be a no-op: %v %v", done, err)
	}
	var n int
	if err := db.Owner.QueryRow(ctx, `SELECT count(*) FROM schema_migrations`).Scan(&n); err != nil || n != 31 {
		t.Fatalf("schema_migrations rows = %d, err %v", n, err)
	}
}

func TestRevisionRoundTripPreservesEverything(t *testing.T) {
	f := setup(t)
	a, _ := f.seed(t, wsA, "x")
	raw := []byte("---\ntitle: T\n---\n# Hi\r\n\x00tail")
	sh := content.SourceHash(raw)
	d := content.CanonicalDocument{SchemaVersion: 1, Metadata: content.DocumentMetadata{Title: "T", Tags: []string{"a", "b"}},
		Blocks:     []content.Block{{ID: "b1", Type: "p", Text: "é ✓", Attributes: []byte(`{"k":1}`)}},
		Extensions: []content.OpaqueExtension{{Namespace: "n", Payload: []byte(`{"z":[1,2]}`)}}}
	h, _ := content.ContentHash(d, 1)
	r := content.Revision{ID: ids.New(), WorkspaceID: a.WorkspaceID, AssetID: a.ID, Sequence: 2, Parents: []identity.ID{*a.HeadRevisionID},
		SchemaVersion: 1, CanonicalizationVer: 1, Document: d, ContentHash: h, SourceHash: &sh,
		Original: content.OriginalRepresentation{Format: content.FormatMarkdown, RawBytes: raw,
			Frontmatter: []byte(`{"title":"T"}`), SourceMetadata: []byte(`{"path":"a.md"}`)},
		CreatedBy: content.Actor{Type: "agent", ID: "bot"}, Message: "m", CreatedAt: now}
	if err := f.db.Runtime.WithinTransaction(ctx, func(ctx context.Context, tx uow.Tx) error { return f.revs.Create(ctx, tx, r) }); err != nil {
		t.Fatal(err)
	}
	got, err := f.revs.Get(ctx, a.WorkspaceID, a.ID, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if string(got.Original.RawBytes) != string(raw) {
		t.Fatal("raw source bytes not preserved byte-for-byte")
	}
	if len(got.Parents) != 1 || got.Parents[0] != *a.HeadRevisionID {
		t.Fatalf("parents: %v", got.Parents)
	}
	if rehash, _ := content.ContentHash(got.Document, got.CanonicalizationVer); rehash != h {
		t.Fatal("content hash changed after JSONB round trip")
	}
	if got.SourceHash == nil || content.SourceHash(got.Original.RawBytes) != *got.SourceHash {
		t.Fatal("source hash no longer matches raw bytes")
	}
	if got.CreatedBy.Type != "agent" || got.Message != "m" || !got.CreatedAt.Equal(now) {
		t.Fatalf("metadata lost: %+v", got)
	}
}

func TestRuntimeRoleCannotMutateHistory(t *testing.T) {
	f := setup(t)
	a, r := f.seed(t, wsA, "")
	r2, err := f.addRevision(t, a, 2, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	stmts := []string{
		`UPDATE content_revisions SET message='x'`,
		`DELETE FROM content_revisions`,
		`TRUNCATE content_revisions`,
		`UPDATE content_revision_parents SET parent_id=parent_id`,
		`DELETE FROM content_revision_parents`,
		`TRUNCATE content_revision_parents`,
		`DELETE FROM content_assets`,
		`UPDATE audit_events SET action='x'`,
		`DELETE FROM audit_events`,
		`INSERT INTO workspaces(id,name) VALUES ('01J00000000000000000000C01','x')`,
	}
	for _, s := range stmts {
		if _, err := f.db.Runtime.Pool.Exec(ctx, s); pgCode(err) != "42501" {
			t.Errorf("%s: want permission denied (42501), got %v", s, err)
		}
	}
	// Even the table owner/superuser is stopped by the defensive triggers.
	for _, s := range []string{`UPDATE content_revisions SET message='x'`, `DELETE FROM content_revisions`,
		`DELETE FROM content_revision_parents`, `TRUNCATE content_revisions CASCADE`} {
		if _, err := f.db.Owner.Exec(ctx, s); pgCode(err) != "23001" {
			t.Errorf("owner %s: want restrict_violation (23001), got %v", s, err)
		}
	}
	got, err := f.revs.Get(ctx, a.WorkspaceID, a.ID, r2.ID)
	if err != nil || got.Message != "" {
		t.Fatalf("history changed: %v %+v", err, got)
	}
}

func TestForeignKeysRejectCrossAssetAndCrossTenant(t *testing.T) {
	f := setup(t)
	a1, r1 := f.seed(t, wsA, "a1")
	a2, _ := f.seed(t, wsA, "a2")
	b1, rb := f.seed(t, wsB, "b1")

	// Parent from another asset (same tenant).
	if _, err := f.addRevision(t, a2, 2, r1.ID); !errors.Is(err, content.ErrParentInvalid) {
		t.Errorf("cross-asset parent: want ErrParentInvalid, got %v", err)
	}
	// Parent from another tenant's asset.
	if _, err := f.addRevision(t, a1, 2, rb.ID); !errors.Is(err, content.ErrParentInvalid) {
		t.Errorf("cross-tenant parent: want ErrParentInvalid, got %v", err)
	}
	// Self-parent on a brand-new revision.
	self := ids.New()
	selfRev := content.Revision{ID: self, WorkspaceID: a1.WorkspaceID, AssetID: a1.ID, Sequence: 7, Parents: []identity.ID{self},
		SchemaVersion: 1, CanonicalizationVer: 1, Document: doc(), Original: content.OriginalRepresentation{Format: content.FormatNative},
		ContentHash: strings.Repeat("c", 64), CreatedBy: content.Actor{Type: "user", ID: "u"}, CreatedAt: now}
	err := f.db.Runtime.WithinTransaction(ctx, func(ctx context.Context, tx uow.Tx) error { return f.revs.Create(ctx, tx, selfRev) })
	if !errors.Is(err, content.ErrParentInvalid) {
		t.Errorf("self parent: %v", err)
	}
	// Edges cannot be attached to an already-committed revision (blocks cycles/rewiring).
	err = f.db.Runtime.WithinTransaction(ctx, func(ctx context.Context, tx uow.Tx) error {
		return f.revs.AddParents(ctx, tx, a1.WorkspaceID, a1.ID, r1.ID, []identity.ID{r1.ID})
	})
	if pgCode(err) != "23001" {
		t.Errorf("late edge: want restrict_violation, got %v", err)
	}
	// Revision claiming the wrong tenant for its asset.
	bad := content.Revision{ID: ids.New(), WorkspaceID: identity.MustParse(wsB), AssetID: a1.ID, Sequence: 9, Parents: []identity.ID{},
		SchemaVersion: 1, CanonicalizationVer: 1, Document: doc(), Original: content.OriginalRepresentation{Format: content.FormatNative},
		ContentHash: strings.Repeat("c", 64), CreatedBy: content.Actor{Type: "user", ID: "u"}, CreatedAt: now}
	if err := f.db.Runtime.WithinTransaction(ctx, func(ctx context.Context, tx uow.Tx) error { return f.revs.Create(ctx, tx, bad) }); pgCode(err) != "23503" {
		t.Errorf("revision with mismatched workspace: want FK violation, got %v", err)
	}
	// Head pointing at another asset's revision (checked at commit: deferred FK).
	_, err = f.db.Owner.Exec(ctx, `UPDATE content_assets SET head_revision_id=$1 WHERE id=$2`, rb.ID.String(), b1.ID.String())
	if err != nil {
		t.Fatalf("own head update should pass: %v", err)
	}
	if _, err = f.db.Owner.Exec(ctx, `UPDATE content_assets SET head_revision_id=$1 WHERE id=$2`, r1.ID.String(), b1.ID.String()); pgCode(err) != "23503" {
		t.Errorf("head from another asset: want FK violation, got %v", err)
	}
}

func TestUniquenessConstraints(t *testing.T) {
	f := setup(t)
	a, r := f.seed(t, wsA, "Same-Slug")
	if _, err := f.addRevision(t, a, 1, r.ID); pgCode(err) != "23505" {
		t.Errorf("duplicate (asset, sequence): want 23505, got %v", err)
	}
	// Slug unique per workspace, case-insensitive; free in another workspace.
	w := identity.MustParse(wsA)
	dup := content.Asset{ID: ids.New(), WorkspaceID: w, Type: "article", Title: "T", Slug: "same-slug", Status: content.StatusDraft, Version: 1, CreatedAt: now, UpdatedAt: now}
	err := f.db.Runtime.WithinTransaction(ctx, func(ctx context.Context, tx uow.Tx) error { return f.assets.Create(ctx, tx, dup) })
	if !errors.Is(err, content.ErrSlugConflict) {
		t.Errorf("duplicate slug: want ErrSlugConflict, got %v", err)
	}
	f.seed(t, wsB, "same-slug") // no panic/fail: other tenant
}

func TestULIDStorageRejectsNonCanonicalIDs(t *testing.T) {
	f := setup(t)
	for _, id := range []string{"01j00000000000000000000c01", "01J00000000000000000000C0", "81J00000000000000000000C01"} {
		if _, err := f.db.Owner.Exec(ctx, `INSERT INTO workspaces(id,name) VALUES ($1,'x')`, id); pgCode(err) != "23514" {
			t.Errorf("%q: want CHECK violation, got %v", id, err)
		}
	}
}

func TestAssetReadsAreWorkspaceScoped(t *testing.T) {
	f := setup(t)
	a, r := f.seed(t, wsA, "")
	other := identity.MustParse(wsB)
	if _, err := f.assets.Get(ctx, other, a.ID); !errors.Is(err, content.ErrAssetNotFound) {
		t.Errorf("cross-tenant Get: %v", err)
	}
	if _, err := f.revs.Get(ctx, other, a.ID, r.ID); !errors.Is(err, content.ErrRevisionNotFound) {
		t.Errorf("cross-tenant revision Get: %v", err)
	}
	if l, err := f.revs.List(ctx, other, a.ID, 0, 10); err != nil || len(l) != 0 {
		t.Errorf("cross-tenant List: %v %v", l, err)
	}
	if _, err := f.assets.Get(ctx, a.WorkspaceID, a.ID); err != nil {
		t.Errorf("own Get: %v", err)
	}
}

func TestOptimisticVersionAndLocking(t *testing.T) {
	f := setup(t)
	a, r := f.seed(t, wsA, "")
	r2, err := f.addRevision(t, a, 2, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	up := func(v int64) error {
		return f.db.Runtime.WithinTransaction(ctx, func(ctx context.Context, tx uow.Tx) error {
			cur, err := f.assets.GetForUpdate(ctx, tx, a.WorkspaceID, a.ID)
			if err != nil {
				return err
			}
			_ = cur
			return f.assets.UpdateHead(ctx, tx, a.WorkspaceID, a.ID, v, r2.ID, now.Add(time.Minute))
		})
	}
	if err := up(99); !errors.Is(err, content.ErrStaleVersion) {
		t.Fatalf("stale version: %v", err)
	}
	if err := up(1); err != nil {
		t.Fatal(err)
	}
	got, _ := f.assets.Get(ctx, a.WorkspaceID, a.ID)
	if got.Version != 2 || *got.HeadRevisionID != r2.ID {
		t.Fatalf("after update: %+v", got)
	}
}

func TestSoftDeletePreservesRevisionHistory(t *testing.T) {
	f := setup(t)
	a, r := f.seed(t, wsA, "gone")
	if _, err := f.db.Runtime.Pool.Exec(ctx, `UPDATE content_assets SET deleted_at=now(), status='deleted' WHERE id=$1`, a.ID.String()); err != nil {
		t.Fatalf("soft delete must be allowed: %v", err)
	}
	if _, err := f.assets.Get(ctx, a.WorkspaceID, a.ID); !errors.Is(err, content.ErrAssetNotFound) {
		t.Errorf("deleted asset must be hidden: %v", err)
	}
	var n int
	_ = f.db.Owner.QueryRow(ctx, `SELECT count(*) FROM content_revisions WHERE asset_id=$1`, a.ID.String()).Scan(&n)
	if n != 1 {
		t.Fatalf("revision history lost: %d", n)
	}
	_ = r
	// Slug is released by soft delete.
	f.seed(t, wsA, "gone")
}

func TestTransactionRollsBackOnError(t *testing.T) {
	f := setup(t)
	w := identity.MustParse(wsA)
	aid := ids.New()
	boom := errors.New("boom")
	err := f.db.Runtime.WithinTransaction(ctx, func(ctx context.Context, tx uow.Tx) error {
		if err := f.assets.Create(ctx, tx, content.Asset{ID: aid, WorkspaceID: w, Type: "article", Title: "T", Status: content.StatusDraft, Version: 1, CreatedAt: now, UpdatedAt: now}); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatal(err)
	}
	if _, err := f.assets.Get(ctx, w, aid); !errors.Is(err, content.ErrAssetNotFound) {
		t.Fatalf("insert must roll back: %v", err)
	}
	// Panic also rolls back and re-panics.
	func() {
		defer func() { _ = recover() }()
		_ = f.db.Runtime.WithinTransaction(ctx, func(ctx context.Context, tx uow.Tx) error {
			_ = f.assets.Create(ctx, tx, content.Asset{ID: aid, WorkspaceID: w, Type: "article", Title: "T", Status: content.StatusDraft, Version: 1, CreatedAt: now, UpdatedAt: now})
			panic("x")
		})
	}()
	if _, err := f.assets.Get(ctx, w, aid); !errors.Is(err, content.ErrAssetNotFound) {
		t.Fatalf("panic must roll back: %v", err)
	}
}

func TestListOrderingAndWindowing(t *testing.T) {
	f := setup(t)
	a, r := f.seed(t, wsA, "")
	prev := r
	for s := int64(2); s <= 5; s++ {
		n, err := f.addRevision(t, a, s, prev.ID)
		if err != nil {
			t.Fatal(err)
		}
		prev = n
	}
	l, err := f.revs.List(ctx, a.WorkspaceID, a.ID, 1, 2)
	if err != nil || len(l) != 2 || l[0].Sequence != 2 || l[1].Sequence != 3 {
		t.Fatalf("window: %v %v", l, err)
	}
	if len(l[0].Parents) != 1 || l[0].Parents[0] != r.ID {
		t.Fatalf("parents in list: %v", l[0].Parents)
	}
}
