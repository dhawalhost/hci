// Package wake lets one process nudge the worker so it does not have to poll
// the database often. A worker that polls every few minutes lets a serverless
// database suspend; this keeps "publish now" and new sign-ups immediate.
package wake

import (
	"context"
	"net/http"
	"time"
)

// Waker is a one-slot signal: many kicks while nobody listens count as one.
type Waker struct{ ch chan struct{} }

// New returns a Waker.
func New() *Waker { return &Waker{ch: make(chan struct{}, 1)} }

// C is closed to nothing; receive from it to learn of a kick.
func (w *Waker) C() <-chan struct{} { return w.ch }

// Kick never blocks.
func (w *Waker) Kick() {
	select {
	case w.ch <- struct{}{}:
	default:
	}
}

// Handler kicks every waker on POST and answers 204. It carries no data and
// starts no work beyond an early poll, so it needs no secret; the network
// policy still limits who can reach it.
func Handler(wakers ...*Waker) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		for _, k := range wakers {
			k.Kick()
		}
		w.WriteHeader(http.StatusNoContent)
	})
}

// Notify returns a function that asks the worker at url to poll now. It
// returns immediately, gives up after two seconds, and ignores failures: the
// worker still polls on its own schedule. An empty url gives a no-op.
func Notify(url string) func() {
	if url == "" {
		return func() {}
	}
	client := &http.Client{Timeout: 2 * time.Second}
	return func() {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, nil)
			if err != nil {
				return
			}
			if resp, err := client.Do(req); err == nil {
				_ = resp.Body.Close()
			}
		}()
	}
}
