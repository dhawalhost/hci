// Package files keeps and serves the owner's sound, video and downloads.
package files

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	// Prefix is where files are served, by the blog and by the editor.
	Prefix = "/files/"
	part   = 1 << 20
	// MaxInDatabase is the largest file kept in the database, which has to stay
	// small enough to back up. MaxInBucket is what Cloudflare lets through.
	MaxInDatabase = 25 << 20
	MaxInBucket   = 95 << 20
	// roomInDatabase is for all files together.
	roomInDatabase = 250 << 20
	pace           = 2 * time.Minute // the longest one piece may take on its way
)

var (
	ErrTooLarge = errors.New("the file is too large")
	ErrFull     = errors.New("no room for more files")
	ErrEmpty    = errors.New("the file is empty")
	ErrCut      = errors.New("the upload was interrupted")
	ErrNotFound = errors.New("no such file")
)

// File is something the owner uploaded.
type File struct {
	ID, Name string
	Size     int64
	Place    string
	Created  time.Time
}

// Address is where the file is served.
func (f File) Address() string { return Prefix + f.ID + "/" + url.PathEscape(f.Name) }

// Kinds that a browser plays itself. Everything else is only ever downloaded,
// so a file can never act as a page of the blog.
var plays = map[string]string{
	".mp3": "audio/mpeg", ".m4a": "audio/mp4", ".aac": "audio/aac", ".ogg": "audio/ogg", ".oga": "audio/ogg", ".opus": "audio/ogg", ".wav": "audio/wav", ".flac": "audio/flac",
	".mp4": "video/mp4", ".m4v": "video/mp4", ".webm": "video/webm", ".mov": "video/quicktime",
}

// Kind is "audio", "video" or "file".
func (f File) Kind() string {
	kind, _, _ := strings.Cut(plays[strings.ToLower(path.Ext(f.Name))], "/")
	if kind == "" {
		return "file"
	}
	return kind
}

// About is the file's type and size in words, such as "PDF, 2.3 MB".
func (f File) About() string {
	ext := strings.ToUpper(strings.TrimPrefix(path.Ext(f.Name), "."))
	if ext == "" || len(ext) > 8 {
		ext = "File"
	}
	return ext + ", " + Bytes(f.Size)
}

// Bytes writes a size as people read it.
func Bytes(n int64) string {
	switch {
	case n >= 1<<20:
		return strings.TrimSuffix(fmt.Sprintf("%.1f", float64(n)/(1<<20)), ".0") + " MB"
	case n >= 1<<10:
		return fmt.Sprintf("%d KB", n>>10)
	}
	return fmt.Sprintf("%d bytes", n)
}

// Clean makes a name safe in an address and on a disk.
func Clean(name string) string {
	name = path.Base(strings.ReplaceAll(name, "\\", "/"))
	name = strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsMark(r) || r == '.' || r == '-' || r == '_' {
			return r
		}
		return '-'
	}, name)
	for strings.Contains(name, "--") {
		name = strings.ReplaceAll(name, "--", "-")
	}
	ext := path.Ext(name)
	if ext == "." || len([]rune(ext)) > 10 {
		ext = ""
	}
	stem := []rune(strings.Trim(strings.TrimSuffix(name, ext), "-."))
	if len(stem) == 0 {
		stem = []rune("file")
	}
	return string(stem[:min(len(stem), 100)]) + ext
}

// Store keeps files in PostgreSQL, or in a bucket if there is one.
type Store struct {
	Pool        *pgxpool.Pool
	WorkspaceID string
	Bucket      *Bucket
}

// Limit is the largest file this store takes.
func (s Store) Limit() int64 {
	if s.Bucket != nil {
		return MaxInBucket
	}
	return MaxInDatabase
}

func (s Store) key(id string) string { return s.WorkspaceID + "/" + id }

// Add stores a file of exactly size bytes. Only one piece of it is in memory at a time.
func (s Store) Add(ctx context.Context, name string, size int64, r io.Reader) (File, error) {
	if size <= 0 {
		return File{}, ErrEmpty
	}
	if size > s.Limit() {
		return File{}, ErrTooLarge
	}
	id := make([]byte, 16)
	_, _ = rand.Read(id) // never fails
	f := File{ID: hex.EncodeToString(id), Name: Clean(name), Size: size, Place: "database"}
	if s.Bucket != nil {
		f.Place = "bucket"
		if err := s.Bucket.put(ctx, s.key(f.ID), io.LimitReader(r, size), size); err != nil {
			return File{}, err
		}
		err := s.insert(ctx, s.Pool, &f)
		if err != nil { // nothing may stay there that no list shows
			clean, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
			defer cancel()
			err = errors.Join(err, s.Bucket.remove(clean, s.key(f.ID)))
		}
		return f, err
	}
	if used, err := s.Used(ctx); err != nil {
		return File{}, err
	} else if used+size > roomInDatabase {
		return File{}, ErrFull
	}
	return f, pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := s.insert(ctx, tx, &f); err != nil {
			return err
		}
		buf := make([]byte, part)
		for n, left := 0, size; left > 0; n++ {
			piece := buf[:min(left, part)]
			if _, err := io.ReadFull(r, piece); err != nil {
				return errors.Join(ErrCut, err)
			}
			if _, err := tx.Exec(ctx, `INSERT INTO file_parts (workspace_id, file_id, n, data) VALUES ($1,$2,$3,$4)`, s.WorkspaceID, f.ID, n, piece); err != nil {
				return err
			}
			left -= int64(len(piece))
		}
		return nil
	})
}

func (s Store) insert(ctx context.Context, db interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, f *File) error {
	return db.QueryRow(ctx, `INSERT INTO files (workspace_id, id, name, size, place) VALUES ($1,$2,$3,$4,$5) RETURNING created_at`,
		s.WorkspaceID, f.ID, f.Name, f.Size, f.Place).Scan(&f.Created)
}

// Used is how much of the database the files take.
func (s Store) Used(ctx context.Context) (n int64, err error) {
	err = s.Pool.QueryRow(ctx, `SELECT COALESCE(sum(size),0)::bigint FROM files WHERE workspace_id=$1 AND place='database'`, s.WorkspaceID).Scan(&n)
	return n, err
}

const columns = `id, name, size, place, created_at`

// List is every file, newest first.
func (s Store) List(ctx context.Context) ([]File, error) {
	rows, err := s.Pool.Query(ctx, `SELECT `+columns+` FROM files WHERE workspace_id=$1 ORDER BY created_at DESC, id`, s.WorkspaceID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[File])
}

// Get finds one file.
func (s Store) Get(ctx context.Context, id string) (File, error) {
	rows, err := s.Pool.Query(ctx, `SELECT `+columns+` FROM files WHERE workspace_id=$1 AND id=$2`, s.WorkspaceID, id)
	if err != nil {
		return File{}, err
	}
	f, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[File])
	if errors.Is(err, pgx.ErrNoRows) {
		return f, ErrNotFound
	}
	return f, err
}

// Remove deletes a file for good.
func (s Store) Remove(ctx context.Context, id string) error {
	f, err := s.Get(ctx, id)
	if err != nil {
		return err
	}
	if f.Place == "bucket" {
		if s.Bucket == nil {
			return errors.New("the bucket this file is in is not set up any more")
		}
		if err := s.Bucket.remove(ctx, s.key(id)); err != nil {
			return err
		}
	}
	_, err = s.Pool.Exec(ctx, `DELETE FROM files WHERE workspace_id=$1 AND id=$2`, s.WorkspaceID, id)
	return err
}

// Open reads a file from any position. Close it.
func (s Store) Open(ctx context.Context, f File) *Reader { return &Reader{ctx: ctx, s: s, f: f} }

// Reader fetches a file piece by piece, as it is read.
type Reader struct {
	ctx    context.Context
	s      Store
	f      File
	at     int64
	piece  []byte        // from the database, what is left of it
	stream io.ReadCloser // from the bucket
	tick   func()        // called before each piece, if set
}

func (r *Reader) Seek(offset int64, whence int) (int64, error) {
	switch whence {
	case io.SeekCurrent:
		offset += r.at
	case io.SeekEnd:
		offset += r.f.Size
	}
	if offset < 0 {
		return 0, errors.New("before the start")
	}
	if offset != r.at {
		_ = r.Close()
		r.at = offset
	}
	return offset, nil
}

func (r *Reader) Close() error {
	var err error
	if r.stream != nil {
		err = r.stream.Close()
	}
	r.stream, r.piece = nil, nil
	return err
}

func (r *Reader) Read(p []byte) (int, error) {
	if r.at >= r.f.Size {
		return 0, io.EOF
	}
	if r.f.Place == "bucket" {
		return r.fromBucket(p)
	}
	if len(r.piece) == 0 {
		if r.tick != nil {
			r.tick()
		}
		err := r.s.Pool.QueryRow(r.ctx, `SELECT data FROM file_parts WHERE workspace_id=$1 AND file_id=$2 AND n=$3`, r.s.WorkspaceID, r.f.ID, r.at/part).Scan(&r.piece)
		if err != nil {
			return 0, err
		}
		skip := r.at % part
		if skip >= int64(len(r.piece)) {
			return 0, io.ErrUnexpectedEOF
		}
		r.piece = r.piece[skip:]
	}
	n := copy(p, r.piece)
	r.piece = r.piece[n:]
	r.at += int64(n)
	return n, nil
}

func (r *Reader) fromBucket(p []byte) (int, error) {
	if r.stream == nil {
		if r.s.Bucket == nil {
			return 0, errors.New("the bucket this file is in is not set up any more")
		}
		var err error
		if r.stream, err = r.s.Bucket.open(r.ctx, r.s.key(r.f.ID), r.at); err != nil {
			return 0, err
		}
	}
	if r.tick != nil {
		r.tick()
	}
	n, err := r.stream.Read(p)
	r.at += int64(n)
	if errors.Is(err, io.EOF) && r.at < r.f.Size {
		err = io.ErrUnexpectedEOF
	}
	return n, err
}

var idRe = regexp.MustCompile(`^[0-9a-f]{32}$`)

// ServeHTTP serves /files/{id}/{name}, whole or in part, so that a player can
// jump. Shared caches keep it for a day, which is how long a deleted file may
// still be found.
func (s Store) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !idRe.MatchString(id) {
		http.NotFound(w, r)
		return
	}
	f, err := s.Get(r.Context(), id)
	switch {
	case errors.Is(err, ErrNotFound):
		http.NotFound(w, r)
		return
	case err != nil:
		http.Error(w, "temporarily unavailable", http.StatusServiceUnavailable)
		return
	}
	contentType, how := plays[strings.ToLower(path.Ext(f.Name))], "inline"
	if contentType == "" {
		contentType, how = "application/octet-stream", "attachment"
		if strings.EqualFold(path.Ext(f.Name), ".pdf") {
			contentType = "application/pdf"
		}
	}
	h := w.Header()
	h.Set("Content-Type", contentType)
	h.Set("Content-Disposition", mime.FormatMediaType(how, map[string]string{"filename": f.Name}))
	h.Set("Cache-Control", "public, max-age=86400")
	h.Set("ETag", `"`+f.ID+`"`)
	h.Set("Content-Security-Policy", "default-src 'none'")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Robots-Tag", "noindex")
	body := s.Open(r.Context(), f)
	defer body.Close()
	control := http.NewResponseController(w)
	body.tick = func() { _ = control.SetWriteDeadline(time.Now().Add(pace)) } // a slow reader is fine, a stuck one is not
	http.ServeContent(w, r, "", f.Created, body)
}

// Upload reads one file from the request's body, which is the file itself.
func (s Store) Upload(w http.ResponseWriter, r *http.Request, name string) (File, error) {
	if r.ContentLength <= 0 {
		return File{}, ErrEmpty
	}
	if r.ContentLength > s.Limit() {
		return File{}, ErrTooLarge
	}
	control := http.NewResponseController(w)
	_ = control.SetWriteDeadline(time.Now().Add(30 * time.Minute))
	return s.Add(r.Context(), name, r.ContentLength, paced{r.Body, func() { _ = control.SetReadDeadline(time.Now().Add(pace)) }})
}

type paced struct {
	io.Reader
	tick func()
}

func (p paced) Read(b []byte) (int, error) {
	p.tick()
	return p.Reader.Read(b)
}
