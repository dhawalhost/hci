// Package pgtest provides isolated, migrated PostgreSQL databases for tests.
//
// If TEST_DATABASE_URL is set (a superuser URL), that server is used.
// Otherwise a private PostgreSQL is started via embedded-postgres (binaries are
// downloaded once and cached). Each test gets its own database cloned from a
// migrated template, and the application pool runs as the least-privileged
// hci_runtime role, so tests prove the app works with limited grants.
package pgtest

import (
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	embedded "github.com/fergusstrange/embedded-postgres"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/dhawalhost/hci/internal/persistence/postgres"
	"github.com/dhawalhost/hci/migrations"
)

var (
	once      sync.Once
	adminURL  string // superuser URL to the maintenance database
	setupErr  error
	counter   int
	counterMu sync.Mutex
	stopFn    func()
)

// Each test binary has its own template: with a shared server, packages run in
// parallel and would drop each other's.
var templateDB = fmt.Sprintf("hci_template_%d", os.Getpid())

// Migrations create cluster-wide roles, so only one binary migrates at a time.
const migrateLock = 0x68636974 // "hcit"

func start() {
	if u := os.Getenv("TEST_DATABASE_URL"); u != "" {
		adminURL = u
	} else {
		port, err := freePort()
		if err != nil {
			setupErr = err
			return
		}
		dir, err := os.MkdirTemp("", "hci-pg-*")
		if err != nil {
			setupErr = err
			return
		}
		cfg := embedded.DefaultConfig().
			Version(embedded.V16).
			Port(uint32(port)).
			RuntimePath(filepath.Join(dir, "rt")).
			DataPath(filepath.Join(dir, "data")).
			BinariesPath(filepath.Join(os.TempDir(), "hci-embedded-pg-binaries")).
			Username("postgres").Password("postgres").Database("postgres").
			StartTimeout(90 * time.Second).
			Logger(io.Discard)
		pg := embedded.NewDatabase(cfg)
		if err := pg.Start(); err != nil {
			setupErr = fmt.Errorf("start embedded postgres: %w", err)
			return
		}
		stopFn = func() { _ = pg.Stop(); _ = os.RemoveAll(dir) }
		adminURL = fmt.Sprintf("postgres://postgres:postgres@127.0.0.1:%d/postgres?sslmode=disable", port)
	}
	setupErr = buildTemplate()
}

func freePort() (int, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port, nil
}

func buildTemplate() error {
	ctx := context.Background()
	c, err := pgx.Connect(ctx, adminURL)
	if err != nil {
		return err
	}
	defer c.Close(ctx) // closing also releases the lock
	if _, err := c.Exec(ctx, `SELECT pg_advisory_lock($1)`, migrateLock); err != nil {
		return err
	}
	_, _ = c.Exec(ctx, `DROP DATABASE IF EXISTS `+templateDB)
	if _, err := c.Exec(ctx, `CREATE DATABASE `+templateDB); err != nil {
		return err
	}
	pool, err := pgxpool.New(ctx, withDB(adminURL, templateDB))
	if err != nil {
		return err
	}
	defer pool.Close()
	_, err = postgres.Migrate(ctx, pool, migrations.FS)
	return err
}

func withDB(base, db string) string {
	cfg, err := pgx.ParseConfig(base)
	if err != nil {
		panic(err)
	}
	return fmt.Sprintf("postgres://%s:%s@%s:%d/%s?sslmode=disable",
		cfg.User, cfg.Password, cfg.Host, cfg.Port, db)
}

// Stop shuts down the embedded server; call from TestMain after m.Run.
func Stop() {
	if adminURL != "" && stopFn == nil { // a server we do not own: leave it clean
		if c, err := pgx.Connect(context.Background(), adminURL); err == nil {
			_, _ = c.Exec(context.Background(), `DROP DATABASE IF EXISTS `+templateDB)
			_ = c.Close(context.Background())
		}
	}
	if stopFn != nil {
		stopFn()
	}
}

// DB is a per-test database.
type DB struct {
	// Runtime is the application pool, running as role hci_runtime.
	Runtime *postgres.DB
	// Owner is the migration-owner/superuser pool (provisioning, assertions).
	Owner *pgxpool.Pool
	Name  string
	URL   string // superuser URL for this database
}

// New creates an isolated migrated database for t.
func New(t testing.TB) *DB {
	t.Helper()
	once.Do(start)
	if setupErr != nil {
		t.Fatalf("pgtest setup: %v", setupErr)
	}
	counterMu.Lock()
	counter++
	name := fmt.Sprintf("hci_t_%d_%d", os.Getpid(), counter)
	counterMu.Unlock()

	ctx := context.Background()
	c, err := pgx.Connect(ctx, adminURL)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close(ctx)
	if _, err := c.Exec(ctx, fmt.Sprintf(`CREATE DATABASE %s TEMPLATE %s`, name, templateDB)); err != nil {
		t.Fatalf("create test db: %v", err)
	}
	url := withDB(adminURL, name)
	owner, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	// A small pool on every machine, so code that needs a second connection while
	// holding one deadlocks here, not in production.
	rt, err := postgres.Connect(ctx, url+"&pool_max_conns=4", func(ctx context.Context, c *pgx.Conn) error {
		_, err := c.Exec(ctx, `SET ROLE hci_runtime`)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		rt.Close()
		owner.Close()
		cc, err := pgx.Connect(ctx, adminURL)
		if err == nil {
			_, _ = cc.Exec(ctx, fmt.Sprintf(`DROP DATABASE IF EXISTS %s WITH (FORCE)`, name))
			cc.Close(ctx)
		}
	})
	return &DB{Runtime: rt, Owner: owner, Name: name, URL: url}
}

// Workspace inserts a workspace as owner and returns its ID string.
func (d *DB) Workspace(t testing.TB, id, name string) {
	t.Helper()
	if _, err := d.Owner.Exec(context.Background(),
		`INSERT INTO workspaces(id, name) VALUES ($1,$2)`, id, name); err != nil {
		t.Fatalf("insert workspace: %v", err)
	}
}
