package files

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

// Bucket is S3-compatible storage, such as Cloudflare R2, Backblaze B2 or MinIO.
type Bucket struct {
	Endpoint string // https://host, without the bucket's name
	Name     string
	Region   string
	KeyID    string
	Secret   string
	HTTP     *http.Client
}

// BucketFrom reads HCI_FILES_*. It returns nil when no bucket is set up.
func BucketFrom(getenv func(string) string) (*Bucket, error) {
	b := &Bucket{Endpoint: strings.TrimRight(getenv("HCI_FILES_ENDPOINT"), "/"), Name: getenv("HCI_FILES_BUCKET"), Region: getenv("HCI_FILES_REGION"),
		KeyID: getenv("HCI_FILES_KEY_ID"), Secret: getenv("HCI_FILES_SECRET_KEY"),
		// No total limit: a long file takes as long as its reader does.
		HTTP: &http.Client{Transport: &http.Transport{DisableCompression: true, Proxy: http.ProxyFromEnvironment, ResponseHeaderTimeout: 60 * time.Second, TLSHandshakeTimeout: 10 * time.Second, IdleConnTimeout: 90 * time.Second},
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	if b.Region == "" {
		b.Region = "auto"
	}
	set := 0
	for _, v := range []string{b.Endpoint, b.Name, b.KeyID, b.Secret} {
		if v != "" {
			set++
		}
	}
	if set == 0 {
		return nil, nil
	}
	u, err := url.Parse(b.Endpoint)
	switch {
	case set < 4:
		return nil, errors.New("HCI_FILES_ENDPOINT, HCI_FILES_BUCKET, HCI_FILES_KEY_ID and HCI_FILES_SECRET_KEY go together")
	case err != nil || u.Host == "" || u.Path != "" || u.User != nil || u.RawQuery != "" ||
		u.Scheme != "https" && (u.Scheme != "http" || u.Hostname() != "localhost" && u.Hostname() != "127.0.0.1"):
		return nil, errors.New("HCI_FILES_ENDPOINT: must be https://host, without a path")
	case strings.ContainsAny(b.Name, "/?#% "):
		return nil, errors.New("HCI_FILES_BUCKET: must be the bucket's name only")
	}
	return b, nil
}

const (
	emptyHash = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	unsigned  = "UNSIGNED-PAYLOAD" // the connection protects the file on its way
)

func mac(key []byte, text string) []byte {
	h := hmac.New(sha256.New, key)
	h.Write([]byte(text))
	return h.Sum(nil)
}

// sign adds an AWS Signature Version 4. Every header already set is signed.
func (b *Bucket) sign(req *http.Request, payload string, now time.Time) {
	at := now.UTC().Format("20060102T150405Z")
	req.Header.Set("X-Amz-Date", at)
	req.Header.Set("X-Amz-Content-Sha256", payload)
	names := []string{"host"}
	for k := range req.Header {
		names = append(names, strings.ToLower(k))
	}
	slices.Sort(names)
	var head strings.Builder
	for _, n := range names {
		v := req.URL.Host
		if n != "host" {
			v = strings.TrimSpace(req.Header.Get(n))
		}
		head.WriteString(n + ":" + v + "\n")
	}
	signed := strings.Join(names, ";")
	sum := sha256.Sum256([]byte(strings.Join([]string{req.Method, req.URL.EscapedPath(), req.URL.RawQuery, head.String(), signed, payload}, "\n")))
	scope := at[:8] + "/" + b.Region + "/s3/aws4_request"
	key := mac(mac(mac(mac([]byte("AWS4"+b.Secret), at[:8]), b.Region), "s3"), "aws4_request")
	req.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential="+b.KeyID+"/"+scope+",SignedHeaders="+signed+",Signature="+
		hex.EncodeToString(mac(key, "AWS4-HMAC-SHA256\n"+at+"\n"+scope+"\n"+hex.EncodeToString(sum[:]))))
}

func (b *Bucket) call(ctx context.Context, method, key string, body io.Reader, size, from int64) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, b.Endpoint+"/"+b.Name+"/"+key, body)
	if err != nil {
		return nil, err
	}
	payload := emptyHash
	if body != nil {
		req.ContentLength, payload = size, unsigned
	}
	if from > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", from))
	}
	b.sign(req, payload, time.Now())
	res, err := b.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	want := map[string][]int{http.MethodPut: {200}, http.MethodGet: {200}, http.MethodDelete: {200, 204, 404}}[method]
	if from > 0 {
		want = []int{206}
	}
	if !slices.Contains(want, res.StatusCode) {
		_ = res.Body.Close()
		return nil, fmt.Errorf("the bucket answered %d", res.StatusCode)
	}
	return res, nil
}

func (b *Bucket) put(ctx context.Context, key string, r io.Reader, size int64) error {
	res, err := b.call(ctx, http.MethodPut, key, r, size, 0)
	if err != nil {
		return err
	}
	return res.Body.Close()
}

func (b *Bucket) remove(ctx context.Context, key string) error {
	res, err := b.call(ctx, http.MethodDelete, key, nil, 0, 0)
	if err != nil {
		return err
	}
	return res.Body.Close()
}

// open reads the object from a position to its end.
func (b *Bucket) open(ctx context.Context, key string, from int64) (io.ReadCloser, error) {
	res, err := b.call(ctx, http.MethodGet, key, nil, 0, from)
	if err != nil {
		return nil, err
	}
	return res.Body, nil
}
