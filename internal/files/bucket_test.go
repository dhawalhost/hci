package files

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

// The "GET Object" example from Amazon's description of Signature Version 4.
func TestSignature(t *testing.T) {
	req, _ := http.NewRequest("GET", "https://examplebucket.s3.amazonaws.com/test.txt", nil)
	req.Header.Set("Range", "bytes=0-9")
	b := &Bucket{Region: "us-east-1", KeyID: "AKIAIOSFODNN7EXAMPLE", Secret: "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY"}
	b.sign(req, emptyHash, time.Date(2013, 5, 24, 0, 0, 0, 0, time.UTC))
	if got := req.Header.Get("Authorization"); !strings.HasSuffix(got, "Signature=f0e8bdb87c964420e857bd35b5d6ed310bd44f0170aba48dd91039c6036bdb41") {
		t.Error(got)
	}
}

func TestBucketFrom(t *testing.T) {
	whole := map[string]string{"HCI_FILES_ENDPOINT": "https://x.example/", "HCI_FILES_BUCKET": "b", "HCI_FILES_KEY_ID": "k", "HCI_FILES_SECRET_KEY": "s"}
	for name, c := range map[string]struct {
		key, value string
		ok         bool
	}{
		"whole":       {"HCI_FILES_REGION", "", true},
		"no secret":   {"HCI_FILES_SECRET_KEY", "", false},
		"plain http":  {"HCI_FILES_ENDPOINT", "http://x.example", false},
		"with a path": {"HCI_FILES_ENDPOINT", "https://x.example/b", false},
		"odd bucket":  {"HCI_FILES_BUCKET", "a/b", false},
	} {
		b, err := BucketFrom(func(k string) string {
			if k == c.key {
				return c.value
			}
			return whole[k]
		})
		if (err == nil) != c.ok || (c.ok && b.Region != "auto") {
			t.Errorf("%s: %v %v", name, b, err)
		}
	}
	if b, err := BucketFrom(func(string) string { return "" }); b != nil || err != nil {
		t.Error("nothing set up is fine", b, err)
	}
}

func TestClean(t *testing.T) {
	for in, want := range map[string]string{
		"My talk (final).PDF": "My-talk-final.PDF", "../../etc/passwd": "passwd", `C:\a\b.mp3`: "b.mp3", "": "file", ".htaccess": "file.htaccess",
		"a\"b\r\n.zip": "a-b.zip", "नमस्ते.pdf": "नमस्ते.pdf", strings.Repeat("x", 300) + ".mp4": strings.Repeat("x", 100) + ".mp4",
	} {
		if got := Clean(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}
