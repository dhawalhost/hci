// Package media stores and serves uploaded images.
package media

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"image"
	_ "image/gif" // register decoders
	_ "image/jpeg"
	_ "image/png"
	"net/http"
	"regexp"
	"strconv"
	"time"

	_ "golang.org/x/image/webp"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	// MaxBytes is the largest accepted upload.
	MaxBytes  = 5 << 20
	maxPixels = 50_000_000
	// Prefix is where pictures are served, by the blog and by the editor.
	Prefix = "/media/"
)

var (
	ErrType     = errors.New("only JPEG, PNG, GIF and WebP pictures can be used")
	ErrTooLarge = errors.New("the picture is larger than 5 MB or 50 megapixels")
	ErrNotFound = errors.New("no such picture")
)

var nameRe = regexp.MustCompile(`^[0-9a-f]{64}\.(jpg|png|gif|webp)$`)

var extensions = map[string]string{"jpeg": "jpg", "png": "png", "gif": "gif", "webp": "webp"}

// Prepare checks that data really is an accepted picture and removes metadata
// such as the camera's location. It returns the bytes to store, their name and
// content type.
func Prepare(data []byte) ([]byte, string, string, error) {
	if len(data) > MaxBytes {
		return nil, "", "", ErrTooLarge
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	ext := extensions[format]
	if err != nil || ext == "" {
		return nil, "", "", ErrType
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > maxPixels/cfg.Height {
		return nil, "", "", ErrTooLarge
	}
	switch format {
	case "jpeg":
		data, err = cleanJPEG(data)
	case "png":
		data, err = cleanPNG(data)
	case "webp":
		data, err = cleanWebP(data)
	}
	if err != nil {
		return nil, "", "", ErrType
	}
	sum := sha256.Sum256(data)
	return data, hex.EncodeToString(sum[:]) + "." + ext, "image/" + format, nil
}

var errMalformed = errors.New("malformed picture")

// cleanJPEG drops EXIF, XMP, IPTC and comments without re-compressing. Only the
// orientation is written back, or phone photos would appear sideways.
func cleanJPEG(b []byte) ([]byte, error) {
	if len(b) < 4 || b[0] != 0xFF || b[1] != 0xD8 {
		return nil, errMalformed
	}
	out := []byte{0xFF, 0xD8}
	var kept []byte
	orientation := uint16(1)
	for i := 2; ; {
		if i+4 > len(b) || b[i] != 0xFF {
			return nil, errMalformed
		}
		marker := b[i+1]
		if marker == 0xFF { // fill byte
			i++
			continue
		}
		if marker == 0xDA { // image data follows
			kept = append(kept, b[i:]...)
			break
		}
		n := int(binary.BigEndian.Uint16(b[i+2:]))
		if n < 2 || i+2+n > len(b) {
			return nil, errMalformed
		}
		switch {
		case marker == 0xE1:
			if o := exifOrientation(b[i+4 : i+2+n]); o != 0 {
				orientation = o
			}
		case marker == 0xED || marker == 0xFE: // IPTC, comment
		default:
			kept = append(kept, b[i:i+2+n]...)
		}
		i += 2 + n
	}
	if orientation > 1 {
		out = append(out, turned(orientation)...)
	}
	return append(out, kept...), nil
}

// turned is the piece of a JPEG that says which way up it is.
func turned(orientation uint16) []byte {
	exif := []byte("Exif\x00\x00MM\x00\x2a\x00\x00\x00\x08\x00\x01\x01\x12\x00\x03\x00\x00\x00\x01\x00\x00\x00\x00\x00\x00\x00\x00")
	binary.BigEndian.PutUint16(exif[24:], orientation)
	return append([]byte{0xFF, 0xE1, 0, byte(len(exif) + 2)}, exif...)
}

// orientationOf reads it back from a JPEG that cleanJPEG has written.
func orientationOf(b []byte) uint16 {
	if len(b) > 6 && b[2] == 0xFF && b[3] == 0xE1 {
		if end := 4 + int(binary.BigEndian.Uint16(b[4:])); end <= len(b) {
			if o := exifOrientation(b[6:end]); o != 0 {
				return o
			}
		}
	}
	return 1
}

// exifOrientation reads tag 0x0112 from an APP1 Exif segment; 0 if absent.
func exifOrientation(s []byte) uint16 {
	t, ok := bytes.CutPrefix(s, []byte("Exif\x00\x00"))
	if !ok || len(t) < 8 {
		return 0
	}
	var order binary.ByteOrder = binary.BigEndian
	if t[0] == 'I' {
		order = binary.LittleEndian
	}
	off := int64(order.Uint32(t[4:]))
	if off+2 > int64(len(t)) {
		return 0
	}
	for e, n := int(off)+2, int(order.Uint16(t[off:])); n > 0 && e+12 <= len(t); e, n = e+12, n-1 {
		if order.Uint16(t[e:]) == 0x0112 {
			if o := order.Uint16(t[e+8:]); o >= 1 && o <= 8 {
				return o
			}
		}
	}
	return 0
}

// cleanPNG drops text, time and EXIF chunks.
func cleanPNG(b []byte) ([]byte, error) {
	const sig = 8
	if len(b) < sig {
		return nil, errMalformed
	}
	out := append([]byte{}, b[:sig]...)
	for i := sig; i < len(b); {
		if i+12 > len(b) {
			return nil, errMalformed
		}
		n := int(binary.BigEndian.Uint32(b[i:]))
		if n < 0 || n > len(b)-i-12 {
			return nil, errMalformed
		}
		switch string(b[i+4 : i+8]) {
		case "tEXt", "zTXt", "iTXt", "eXIf", "tIME":
		default:
			out = append(out, b[i:i+12+n]...)
		}
		i += 12 + n
		if string(b[i-n-8:i-n-4]) == "IEND" {
			break // anything after the end is not part of the picture
		}
	}
	return out, nil
}

// cleanWebP drops the EXIF and XMP chunks.
func cleanWebP(b []byte) ([]byte, error) {
	const head = 12
	if len(b) < head || string(b[:4]) != "RIFF" || string(b[8:head]) != "WEBP" {
		return nil, errMalformed
	}
	end := 8 + int64(binary.LittleEndian.Uint32(b[4:]))
	if end > int64(len(b)) {
		return nil, errMalformed
	}
	out := append([]byte{}, b[:head]...)
	for i := head; i+8 <= int(end); {
		n := int64(binary.LittleEndian.Uint32(b[i+4:]))
		next := int64(i) + 8 + n + n%2
		if int64(i)+8+n > end {
			return nil, errMalformed
		}
		next = min(next, end)
		chunk := b[i:next]
		switch string(b[i : i+4]) {
		case "EXIF", "XMP ":
		case "VP8X":
			at := len(out)
			out = append(out, chunk...)
			if n > 0 {
				out[at+8] &^= 0x08 | 0x04 // the flags that say EXIF and XMP follow
			}
		default:
			out = append(out, chunk...)
		}
		i = int(next)
	}
	binary.LittleEndian.PutUint32(out[4:], uint32(len(out)-8)) // #nosec G115 -- no longer than the upload
	return out, nil
}

// Store keeps pictures in PostgreSQL, per workspace.
type Store struct {
	Pool        *pgxpool.Pool
	WorkspaceID string
}

// Save prepares and stores a picture and returns its address.
func (s Store) Save(ctx context.Context, data []byte) (string, error) {
	data, name, contentType, err := Prepare(data)
	if err != nil {
		return "", err
	}
	width, height, copies := shape(data)
	return Prefix + name, pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO media (workspace_id, name, content_type, data, width, height) VALUES ($1,$2,$3,$4,NULLIF($5,0),NULLIF($6,0))
			ON CONFLICT (workspace_id, name) DO UPDATE SET width=EXCLUDED.width, height=EXCLUDED.height`, s.WorkspaceID, name, contentType, data, width, height); err != nil {
			return err
		}
		for _, c := range copies {
			if _, err := tx.Exec(ctx, `INSERT INTO media_sizes (workspace_id, name, width, content_type, data) VALUES ($1,$2,$3,$4,$5) ON CONFLICT DO NOTHING`,
				s.WorkspaceID, name, c.width, c.kind, c.data); err != nil {
				return err
			}
		}
		return nil
	})
}

// Picture is what is known of an uploaded picture without opening it.
type Picture struct {
	Name          string
	Size          int64 // with its smaller copies
	Width, Height int   // 0 if not known
	Created       time.Time
}

// Address is where the picture is served.
func (p Picture) Address() string { return Prefix + p.Name }

// List returns every picture, the newest first.
func (s Store) List(ctx context.Context) ([]Picture, error) {
	rows, err := s.Pool.Query(ctx, `SELECT m.name, octet_length(m.data) + COALESCE((SELECT sum(octet_length(z.data)) FROM media_sizes z WHERE z.workspace_id=m.workspace_id AND z.name=m.name), 0),
		COALESCE(m.width, 0), COALESCE(m.height, 0), m.created_at FROM media m WHERE m.workspace_id=$1 ORDER BY m.created_at DESC, m.name`, s.WorkspaceID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Picture])
}

// Remove deletes a picture and its smaller copies.
func (s Store) Remove(ctx context.Context, name string) error {
	tag, err := s.Pool.Exec(ctx, `DELETE FROM media WHERE workspace_id=$1 AND name=$2`, s.WorkspaceID, name)
	if err == nil && tag.RowsAffected() == 0 {
		err = ErrNotFound
	}
	return err
}

// ServeHTTP serves /media/{name}, and with ?w= a smaller copy. Caches keep it
// for a day, which is how long a deleted picture may still be found.
func (s Store) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !nameRe.MatchString(name) {
		http.NotFound(w, r)
		return
	}
	var data []byte
	var contentType string
	err := pgx.ErrNoRows
	if w := wanted(r.URL.Query().Get("w")); w > 0 {
		err = s.Pool.QueryRow(r.Context(), `SELECT content_type, data FROM media_sizes WHERE workspace_id=$1 AND name=$2 AND width=$3`,
			s.WorkspaceID, name, w).Scan(&contentType, &data)
	}
	if errors.Is(err, pgx.ErrNoRows) { // no such copy: the original does as well
		err = s.Pool.QueryRow(r.Context(), `SELECT content_type, data FROM media WHERE workspace_id=$1 AND name=$2`,
			s.WorkspaceID, name).Scan(&contentType, &data)
	}
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		http.NotFound(w, r)
		return
	case err != nil:
		http.Error(w, "temporarily unavailable", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", contentType)
	// A name never gets other bytes, but the picture can be deleted: ask again after a day.
	w.Header().Set("Cache-Control", "public, max-age=86400")
	w.Header().Set("ETag", `"`+name[:32]+"-"+strconv.Itoa(len(data))+`"`)
	w.Header().Set("Content-Security-Policy", "default-src 'none'")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(data)) // answers 304 to who has it already
}
