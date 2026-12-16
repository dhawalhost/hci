// Package identity provides strict ULID identity primitives.
package identity

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/oklog/ulid/v2"
)

// ID is a 128-bit ULID. Its canonical text form is 26 uppercase Crockford
// base32 characters.
type ID ulid.ULID

// ErrInvalidID is returned when text is not a valid ULID.
var ErrInvalidID = errors.New("identity: invalid ULID")

// Parse strictly parses a 26-character ULID. Lowercase input is accepted and
// normalised; String always yields uppercase.
func Parse(s string) (ID, error) {
	if len(s) != ulid.EncodedSize {
		return ID{}, fmt.Errorf("%w: length %d", ErrInvalidID, len(s))
	}
	u, err := ulid.ParseStrict(s)
	if err != nil {
		return ID{}, fmt.Errorf("%w: %v", ErrInvalidID, err)
	}
	return ID(u), nil
}

// MustParse panics on invalid input. For tests and constants only.
func MustParse(s string) ID {
	id, err := Parse(s)
	if err != nil {
		panic(err)
	}
	return id
}

func (id ID) String() string { return ulid.ULID(id).String() }

// IsZero reports whether id is the all-zero value.
func (id ID) IsZero() bool { return id == ID{} }

// Time returns the timestamp embedded in the ULID.
func (id ID) Time() time.Time { return ulid.Time(ulid.ULID(id).Time()) }

func (id ID) MarshalText() ([]byte, error) { return []byte(id.String()), nil }

func (id *ID) UnmarshalText(b []byte) error {
	p, err := Parse(string(b))
	if err != nil {
		return err
	}
	*id = p
	return nil
}

// Generator creates ULIDs from an injected clock and entropy source, so tests
// can be deterministic. It is safe for concurrent use and monotonic within a
// millisecond.
type Generator struct {
	mu      sync.Mutex
	clock   func() time.Time
	entropy io.Reader
	mono    io.Reader
}

// NewGenerator builds a Generator. Entropy need not be goroutine-safe.
func NewGenerator(clock func() time.Time, entropy io.Reader) *Generator {
	return &Generator{clock: clock, entropy: entropy, mono: ulid.Monotonic(entropy, 0)}
}

// NewSystemGenerator uses wall-clock time and crypto/rand.
func NewSystemGenerator() *Generator {
	return NewGenerator(time.Now, rand.Reader)
}

// New returns a fresh ID.
func (g *Generator) New() ID {
	g.mu.Lock()
	defer g.mu.Unlock()
	ms := ulid.Timestamp(g.clock())
	u, err := ulid.New(ms, g.mono)
	if err != nil {
		// Monotonic overflow within one millisecond: fall back to fresh entropy.
		u, err = ulid.New(ms, g.entropy)
		if err != nil {
			panic(fmt.Sprintf("identity: entropy failure: %v", err))
		}
	}
	return ID(u)
}
