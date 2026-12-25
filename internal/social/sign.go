package social

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Servers prove who sent a request with draft-cavage HTTP signatures: RSA with
// SHA-256 over a few headers. The later RFC 9421 is not needed yet: Mastodon still
// sends and takes this one, and so does everybody else.

var errSignature = errors.New("social: bad signature")

func newKey() (private, public string, err error) {
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return "", "", err
	}
	priv, err := x509.MarshalPKCS8PrivateKey(k)
	if err != nil {
		return "", "", err
	}
	pub, err := x509.MarshalPKIXPublicKey(&k.PublicKey)
	if err != nil {
		return "", "", err
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: priv})),
		string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: pub})), nil
}

func parsePrivate(text string) (*rsa.PrivateKey, error) {
	b, _ := pem.Decode([]byte(text))
	if b == nil {
		return nil, errors.New("social: the account's key cannot be read")
	}
	k, err := x509.ParsePKCS8PrivateKey(b.Bytes)
	if err != nil {
		return nil, errors.New("social: the account's key cannot be read")
	}
	r, ok := k.(*rsa.PrivateKey)
	if !ok {
		return nil, errors.New("social: the account's key is of the wrong kind")
	}
	return r, nil
}

func parsePublic(text string) (*rsa.PublicKey, error) {
	b, _ := pem.Decode([]byte(text))
	if b == nil {
		return nil, errSignature
	}
	if k, err := x509.ParsePKCS1PublicKey(b.Bytes); err == nil {
		return k, nil
	}
	k, err := x509.ParsePKIXPublicKey(b.Bytes)
	if err != nil {
		return nil, errSignature
	}
	r, ok := k.(*rsa.PublicKey)
	if !ok || r.N.BitLen() < 1024 || r.N.BitLen() > 8192 {
		return nil, errSignature
	}
	return r, nil
}

func digest(body []byte) string {
	sum := sha256.Sum256(body)
	return "SHA-256=" + base64.StdEncoding.EncodeToString(sum[:])
}

// sign adds the headers another server checks. body is nil for a GET.
func sign(req *http.Request, id string, key *rsa.PrivateKey, body []byte, now time.Time) error {
	req.Header.Set("Date", now.UTC().Format(http.TimeFormat))
	names := []string{"(request-target)", "host", "date"}
	if body != nil {
		req.Header.Set("Digest", digest(body))
		names = append(names, "digest")
	}
	heads := map[string]string{"host": req.URL.Host, "date": req.Header.Get("Date"), "digest": req.Header.Get("Digest")}
	sum := sha256.Sum256([]byte(signed(names, req.Method, req.URL.RequestURI(), heads)))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
	if err != nil {
		return err
	}
	req.Header.Set("Signature", fmt.Sprintf(`keyId="%s",algorithm="rsa-sha256",headers="%s",signature="%s"`,
		id, strings.Join(names, " "), base64.StdEncoding.EncodeToString(sig)))
	return nil
}

func signed(names []string, method, target string, heads map[string]string) string {
	lines := make([]string, len(names))
	for i, n := range names {
		if n == "(request-target)" {
			lines[i] = n + ": " + strings.ToLower(method) + " " + target
		} else {
			lines[i] = n + ": " + heads[n]
		}
	}
	return strings.Join(lines, "\n")
}

var signaturePart = regexp.MustCompile(`([a-zA-Z]+)="([^"]*)"`)

// signature is the header, taken apart.
type signature struct {
	KeyID string
	names []string
	value []byte
}

func parseSignature(header string) (signature, error) {
	var s signature
	for _, m := range signaturePart.FindAllStringSubmatch(header, 12) {
		switch m[1] {
		case "keyId":
			s.KeyID = m[2]
		case "headers":
			s.names = strings.Fields(strings.ToLower(m[2]))
		case "signature":
			v, err := base64.StdEncoding.DecodeString(m[2])
			if err != nil {
				return s, errSignature
			}
			s.value = v
		}
	}
	if s.KeyID == "" || len(s.value) == 0 || len(s.names) > 12 {
		return s, errSignature
	}
	return s, nil
}

// Heads keeps the headers of an incoming message that its signature covers, so the
// worker can check it later. False: it is not signed, so there is no use in keeping it.
func Heads(r *http.Request) (map[string]string, bool) {
	s, err := parseSignature(r.Header.Get("Signature"))
	if err != nil {
		return nil, false
	}
	h := map[string]string{"signature": r.Header.Get("Signature")}
	size := len(h["signature"])
	for _, n := range s.names {
		if n != "(request-target)" && n != "host" && n != "signature" {
			h[n] = strings.Join(r.Header.Values(n), ", ")
			size += len(n) + len(h[n])
		}
	}
	return h, size <= 8<<10
}

// check verifies a message sent to path on host, which arrived at the given time.
// The four headers must all be covered: without them a message could be changed,
// or an old one sent again.
func (s signature) check(key *rsa.PublicKey, heads map[string]string, host, path string, body []byte, arrived time.Time) error {
	for _, n := range []string{"(request-target)", "host", "date", "digest"} {
		if !slices.Contains(s.names, n) {
			return fmt.Errorf("%w: %s is not covered", errSignature, n)
		}
	}
	sent, err := http.ParseTime(heads["date"])
	if err != nil || arrived.Sub(sent).Abs() > 12*time.Hour {
		return fmt.Errorf("%w: wrong date", errSignature)
	}
	alg, sum, _ := strings.Cut(heads["digest"], "=")
	if !strings.EqualFold(alg, "sha-256") || subtle.ConstantTimeCompare([]byte("SHA-256="+sum), []byte(digest(body))) != 1 {
		return fmt.Errorf("%w: wrong digest", errSignature)
	}
	all := map[string]string{"host": host}
	for _, n := range s.names {
		if n != "host" {
			all[n] = heads[n]
		}
	}
	hash := sha256.Sum256([]byte(signed(s.names, http.MethodPost, path, all)))
	if rsa.VerifyPKCS1v15(key, crypto.SHA256, hash[:], s.value) != nil {
		return errSignature
	}
	return nil
}
