package plugins

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/dhawalhost/gokit/circuitbreaker"

	"github.com/dhawalhost/hci/internal/identity"
)

// Header names. They are the ones gokit's webhook package uses, so a plugin
// written in Go can verify a delivery with webhook.InboundMiddleware.
const (
	HeaderSignature = "X-Webhook-Signature"
	HeaderTimestamp = "X-Webhook-Timestamp"
	HeaderEvent     = "X-Webhook-Event"
)

// Sign returns the hex HMAC-SHA256 of timestamp + "." + body. It is gokit's
// webhook.ComputeSignature, written out so HCI does not import the zap and
// OpenTelemetry packages that gokit's webhook package brings along.
func Sign(body []byte, timestamp string, secret []byte) string {
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(timestamp))
	mac.Write([]byte("."))
	mac.Write(body)
	return hex.EncodeToString(mac.Sum(nil))
}

// SecretResolver reads a plugin's signing secret.
type SecretResolver interface {
	Resolve(ws identity.ID, ref string) (string, error)
}

// Dispatcher sends deliveries. Each plugin has its own circuit breaker, so one
// that is down costs the others nothing.
type Dispatcher struct {
	Deliveries DeliveryStore
	Plugins    Store
	Secrets    SecretResolver
	HTTP       *Client
	Clock      func() time.Time
	Log        *slog.Logger

	// Bundled plugins that announce posts need the post's title and address,
	// and the one that emails needs a mail account. Both are optional.
	Posts PostLookup
	Mail  Mailer

	Batch       int           // deliveries claimed at once; default 20
	Lease       time.Duration // how long a claim holds; default 2m
	CallTimeout time.Duration // one POST; default 10s
	MaxAttempts int           // default 8
	BackoffBase time.Duration // default 30s
	BackoffCap  time.Duration // default 1h
	Jitter      func() float64
	// Wake ends the sleep early: a delivery was just queued.
	Wake <-chan struct{}

	mu       sync.Mutex
	breakers map[identity.ID]*circuitbreaker.CircuitBreaker
}

func (d *Dispatcher) defaults() {
	if d.Batch == 0 {
		d.Batch = 20
	}
	if d.Lease == 0 {
		d.Lease = 2 * time.Minute
	}
	if d.CallTimeout == 0 {
		d.CallTimeout = 10 * time.Second
	}
	if d.MaxAttempts == 0 {
		d.MaxAttempts = 8
	}
	if d.BackoffBase == 0 {
		d.BackoffBase = 30 * time.Second
	}
	if d.BackoffCap == 0 {
		d.BackoffCap = time.Hour
	}
	if d.Jitter == nil {
		d.Jitter = rand.Float64
	}
	if d.Log == nil {
		d.Log = slog.Default()
	}
}

// Backoff is how long to wait after the nth failed attempt: doubling, capped,
// with up to a fifth of jitter either way.
func (d *Dispatcher) Backoff(attempt int) time.Duration {
	d.defaults()
	b := d.BackoffBase
	for i := 1; i < attempt && b < d.BackoffCap; i++ {
		b *= 2
	}
	b = min(b, d.BackoffCap)
	return time.Duration(float64(b) * (0.8 + 0.4*d.Jitter()))
}

func (d *Dispatcher) breaker(p Plugin) *circuitbreaker.CircuitBreaker {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.breakers == nil {
		d.breakers = map[identity.ID]*circuitbreaker.CircuitBreaker{}
	}
	cb, ok := d.breakers[p.ID]
	if !ok {
		cb = circuitbreaker.New(circuitbreaker.Config{Name: "plugin:" + p.Name, MaxFailures: 5, ResetTimeout: 30 * time.Second,
			ResetTimeoutJitter: 0.2, MaxHalfOpenRequests: 1})
		d.breakers[p.ID] = cb
	}
	return cb
}

// errRetry marks a failure worth another attempt.
type errRetry struct {
	status int
	msg    string
}

func (e *errRetry) Error() string { return e.msg }

// RunOnce sends the deliveries that are due and reports how many it handled.
func (d *Dispatcher) RunOnce(ctx context.Context) (int, error) {
	d.defaults()
	ds, err := d.Deliveries.Claim(ctx, d.Clock().UTC(), d.Lease, d.Batch)
	if err != nil {
		return 0, err
	}
	for _, dl := range ds {
		if ctx.Err() != nil {
			return len(ds), ctx.Err()
		}
		d.handle(ctx, dl)
	}
	return len(ds), nil
}

func (d *Dispatcher) handle(ctx context.Context, dl Delivery) {
	now := d.Clock().UTC()
	fail := func(status string, httpStatus int, why string) {
		d.finish(ctx, dl, status, now, httpStatus, why)
	}
	p, err := d.Plugins.Get(ctx, nil, dl.WorkspaceID, dl.PluginID)
	if err != nil || p.Status != StatusEnabled {
		fail(DeliveryCancelled, 0, "the plugin is not enabled")
		return
	}
	secret, err := d.Secrets.Resolve(dl.WorkspaceID, p.SecretRef)
	if err != nil {
		// Our fault, not the plugin's: try again later without counting it.
		d.Log.Error("plugins: signing secret unavailable", "plugin", p.Name, "err", err)
		_ = d.Deliveries.Release(ctx, dl.ID, now.Add(d.Backoff(1)))
		return
	}
	var status int
	err = d.breaker(p).ExecuteCtx(ctx, func(ctx context.Context) error {
		var e error
		status, e = d.post(ctx, p, dl, []byte(secret))
		return e
	})
	var retry *errRetry
	switch {
	case err == nil:
		d.finish(ctx, dl, DeliveryDelivered, now, status, "")
	case errors.Is(err, circuitbreaker.ErrOpen):
		// Not tried at all, so it does not use up an attempt.
		_ = d.Deliveries.Release(ctx, dl.ID, now.Add(30*time.Second))
	case errors.As(err, &retry):
		if dl.Attempts >= d.MaxAttempts {
			fail(DeliveryFailed, retry.status, "gave up: "+retry.msg)
			return
		}
		next := now.Add(d.Backoff(dl.Attempts))
		_ = d.Deliveries.Finish(ctx, dl.ID, DeliveryPending, next, retry.status, retry.msg, now)
	default:
		fail(DeliveryFailed, status, err.Error())
	}
}

func (d *Dispatcher) finish(ctx context.Context, dl Delivery, status string, now time.Time, httpStatus int, why string) {
	if err := d.Deliveries.Finish(ctx, dl.ID, status, now, httpStatus, why, now); err != nil {
		d.Log.Error("plugins: record delivery", "delivery", dl.ID.String(), "err", err)
	}
}

// post makes one attempt. A 4xx other than 408 and 429 is the plugin refusing
// the event for good, so it is returned as a plain error (and does not trip the
// breaker: the plugin is up). Network failures, timeouts, 408, 429 and 5xx are
// retried.
func (d *Dispatcher) post(ctx context.Context, p Plugin, dl Delivery, secret []byte) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, d.CallTimeout)
	defer cancel()
	if b, ok := BuiltinOf(p); ok {
		return d.postBuiltin(ctx, b, p, dl, string(secret))
	}
	var req *http.Request
	var err error
	{
		ts := strconv.FormatInt(d.Clock().UTC().Unix(), 10)
		req, err = http.NewRequestWithContext(ctx, http.MethodPost, p.BaseURL+EventsPath, bytes.NewReader(dl.Payload))
		if err == nil {
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("User-Agent", "hci-plugin-host")
			req.Header.Set(HeaderSignature, Sign(dl.Payload, ts, secret))
			req.Header.Set(HeaderTimestamp, ts)
			req.Header.Set(HeaderEvent, dl.Event)
			req.Header.Set("Idempotency-Key", dl.ID.String())
		}
	}
	if err != nil {
		return 0, err
	}
	resp, err := d.HTTP.Do(req)
	if err != nil {
		if errors.Is(err, ErrBlockedAddress) {
			return 0, err // permanent: the address is not allowed
		}
		return 0, &errRetry{msg: truncate("request failed: " + err.Error())}
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
	switch c := resp.StatusCode; {
	case c >= 200 && c < 300:
		return c, nil
	case c == http.StatusRequestTimeout || c == http.StatusTooManyRequests || c >= 500:
		return c, &errRetry{status: c, msg: fmt.Sprintf("plugin answered %d", c)}
	default:
		return c, fmt.Errorf("plugin refused the event with %d", c)
	}
}

// postBuiltin delivers an event to a plugin that ships with HCI: the settings
// are the "secret", and HCI makes the request itself.
func (d *Dispatcher) postBuiltin(ctx context.Context, b Builtin, p Plugin, dl Delivery, settings string) (int, error) {
	var env Envelope
	if err := json.Unmarshal(dl.Payload, &env); err != nil {
		return 0, err
	}
	x := Exec{Cfg: ParseConfig(settings), Env: env, Key: dl.ID.String(), HTTP: d.HTTP, Mail: d.Mail}
	if d.Posts != nil {
		if agg, err := identity.Parse(env.AggregateID); err == nil {
			if post, ok, err := d.Posts.Post(ctx, dl.WorkspaceID, agg); err != nil {
				return 0, &errRetry{msg: "could not read the post"}
			} else if ok {
				x.Post, x.HavePost = post, true
			}
		}
	}
	_, err := b.run(ctx, x)
	var retry *errRetry
	switch {
	case err == nil:
		return http.StatusOK, nil
	case errors.As(err, &retry):
		return retry.status, err
	}
	return 0, err
}

func truncate(s string) string {
	if len(s) > 200 {
		return s[:200]
	}
	return s
}

// Run sends deliveries until ctx ends. It sleeps until the next one falls due
// or until woken, and wakes at least every poll, so an idle system makes no
// database calls between those moments.
func (d *Dispatcher) Run(ctx context.Context, poll time.Duration) {
	d.defaults()
	for ctx.Err() == nil {
		for {
			n, err := d.RunOnce(ctx)
			if err != nil {
				if ctx.Err() == nil {
					d.Log.Error("plugins: dispatch", "err", err)
				}
				break
			}
			if n == 0 {
				break
			}
		}
		wait := poll
		if at, ok, err := d.Deliveries.NextDue(ctx); err == nil && ok {
			wait = min(max(at.Sub(d.Clock()), time.Second), poll)
		}
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
		case <-d.Wake:
		case <-t.C:
		}
		t.Stop()
	}
}
