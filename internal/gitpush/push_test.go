package gitpush_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/dhawalhost/hci/internal/app"
	"github.com/dhawalhost/hci/internal/auth"
	"github.com/dhawalhost/hci/internal/gitpush"
	"github.com/dhawalhost/hci/internal/identity"
	"github.com/dhawalhost/hci/internal/testutil/pgtest"
	httptransport "github.com/dhawalhost/hci/internal/transport/http"
)

func TestMain(m *testing.M) {
	code := m.Run()
	pgtest.Stop()
	os.Exit(code)
}

const (
	ws    = "01J00000000000000000000A01"
	token = "token-for-git-push-000001"
	agent = "token-for-an-assistant-001"
)

type env struct {
	t     *testing.T
	repo  string
	url   string
	clock int
}

func setup(t *testing.T) *env {
	t.Helper()
	db := pgtest.New(t)
	db.Workspace(t, ws, "A")
	ids := identity.NewGenerator(time.Now, rand.New(rand.NewSource(7)))
	authn, err := auth.ParseStaticTokens(token + "=" + ws + ":ci:service," + agent + "=" + ws + ":bot:agent")
	if err != nil {
		t.Fatal(err)
	}
	adapters := app.NewAdapters(db.Runtime, ids, time.Now, "https://blog.test")
	pub := app.NewPublishingService(db.Runtime, ids, time.Now, adapters)
	srv := httptest.NewServer(httptransport.NewHandler(httptransport.Deps{
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Content: app.NewContentService(db.Runtime, ids, time.Now),
		Publishing: pub, Auth: authn, DB: db.Runtime, IDs: ids, MaxBodyBytes: 1 << 20,
	}))
	t.Cleanup(srv.Close)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	worker := app.NewPublishingWorker(db.Runtime, ids, time.Now, adapters, "test")
	go func() {
		defer close(done)
		for ctx.Err() == nil {
			if did, _ := worker.RunOnce(ctx); !did {
				time.Sleep(50 * time.Millisecond)
			}
		}
	}()
	t.Cleanup(func() { cancel(); <-done })

	e := &env{t: t, repo: t.TempDir(), url: srv.URL}
	e.git("init", "-q", "-b", "main")
	e.git("remote", "add", "origin", "https://someone:secret@github.com/acme/blog.git")
	e.register("owned_blog")
	return e
}

// register adds the destination the tests publish to.
func (e *env) register(kind string) {
	e.t.Helper()
	req, _ := http.NewRequest("POST", e.url+"/v1/destinations", strings.NewReader(`{"kind":"`+kind+`","account_id":"blog"}`))
	req.Header.Set("Authorization", "Bearer "+token)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != 201 {
		body, _ := io.ReadAll(res.Body)
		e.t.Fatalf("destination: %d %s", res.StatusCode, body)
	}
}

func (e *env) git(args ...string) {
	e.t.Helper()
	// Commits get rising, fixed times so their order never depends on speed.
	when := strconv.Itoa(1_750_000_000+e.clock*60) + " +0000"
	cmd := exec.Command("git", append([]string{"-C", e.repo, "-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false"}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_DATE="+when, "GIT_COMMITTER_DATE="+when)
	if out, err := cmd.CombinedOutput(); err != nil {
		e.t.Fatalf("git %v: %v: %s", args, err, out)
	}
}

func (e *env) write(name, body string) {
	e.t.Helper()
	p := filepath.Join(e.repo, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		e.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) commit(message string) {
	e.clock++
	e.git("add", "-A")
	e.git("commit", "-q", "-m", message)
}

func (e *env) push(tok string, publish ...string) (string, error) {
	var out strings.Builder
	err := gitpush.Push(context.Background(), gitpush.Options{Dir: e.repo, Paths: []string{"posts"}, API: e.url, Token: tok,
		Publish: publish, Wait: 20 * time.Second, Out: &out})
	return out.String(), err
}

func has(t *testing.T, out string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(out, w) {
			t.Fatalf("output lacks %q:\n%s", w, out)
		}
	}
}

const body = "---\ntitle: Hello\nslug: hello\n---\n# Hello\n\nThe first paragraph of a post that is long enough for git to follow.\n\n" +
	"A second paragraph.\n\nA third paragraph.\n"

func TestPushFollowsAFileThroughItsLife(t *testing.T) {
	e := setup(t)
	e.write("posts/hello.md", body)
	e.write("posts/wip.md", "---\ntitle: Later\ndraft: true\n---\nNot yet.\n")
	e.write("README.md", "not a post\n")
	e.commit("first")

	out, err := e.push(token, "owned_blog")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	has(t, out, "posts/hello.md  new post", "posts/hello.md  published to owned_blog at https://blog.test/posts/hello",
		"posts/wip.md  new post", "posts/wip.md  not published: the file says it is a draft")
	if strings.Contains(out, "README") {
		t.Fatalf("pushed a file outside the folder:\n%s", out)
	}

	// Running again changes nothing and publishes nothing.
	out, err = e.push(token, "owned_blog")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	has(t, out, "posts/hello.md  unchanged", "posts/hello.md  already on owned_blog")

	// A rename and then an edit stay the same post.
	e.git("mv", "posts/hello.md", "posts/greeting.md")
	e.commit("rename")
	e.write("posts/greeting.md", body+"\nA new last paragraph.\n")
	e.commit("edit")
	out, err = e.push(token, "owned_blog")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	has(t, out, "posts/greeting.md  new version", "posts/greeting.md  published to owned_blog at https://blog.test/posts/hello")

	// A new file at the old name is a new post, not the old one.
	e.write("posts/hello.md", "---\ntitle: Another\n---\nSomething else entirely.\n")
	e.commit("reuse the name")
	out, err = e.push(token)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	has(t, out, "posts/hello.md  new post", "posts/greeting.md  unchanged")
}

func TestPushRefusals(t *testing.T) {
	e := setup(t)
	e.write("posts/hello.md", body)
	e.commit("first")

	out, err := e.push(agent)
	if err == nil {
		t.Fatalf("an agent token pushed:\n%s", out)
	}
	has(t, out, "not_allowed_for_agent")

	if _, err := e.push(token, "devto"); err == nil || !strings.Contains(err.Error(), "matches 0 destinations") {
		t.Fatal(err)
	}

	err = gitpush.Push(context.Background(), gitpush.Options{Dir: e.repo, Paths: []string{"posts"},
		API: "http://hci.example.com", Token: token, Out: io.Discard})
	if err == nil || !strings.Contains(err.Error(), "https") {
		t.Fatal(err)
	}

	// The token never travels with what the remote URL carries.
	var dry strings.Builder
	if err := gitpush.Push(context.Background(), gitpush.Options{Dir: e.repo, Paths: []string{"posts"}, DryRun: true, Out: &dry}); err != nil {
		t.Fatal(err)
	}
	has(t, dry.String(), "from github/acme/blog")
	if strings.Contains(dry.String(), "secret") {
		t.Fatal("credentials from the remote URL were printed")
	}
}

// editElsewhere adds a version of the post as the editor would, without Git.
func (e *env) editElsewhere(title string) {
	e.t.Helper()
	var list struct {
		Items []struct {
			ID   string `json:"id"`
			Head string `json:"head_revision_id"`
		} `json:"items"`
	}
	e.call("GET", "/v1/assets", nil, &list)
	a := list.Items[0]
	e.call("POST", "/v1/assets/"+a.ID+"/revisions", map[string]any{
		"base_revision_id": a.Head, "allow_branch": false,
		"original": map[string]any{"format": "markdown", "raw": title},
		"document": map[string]any{"schema_version": 1, "metadata": map[string]any{"title": title},
			"blocks": []map[string]any{{"id": "b1", "type": "paragraph", "text": title}}},
	}, nil)
}

func (e *env) call(method, path string, in, out any) {
	e.t.Helper()
	var rd io.Reader
	if in != nil {
		j, _ := json.Marshal(in)
		rd = bytes.NewReader(j)
	}
	req, _ := http.NewRequest(method, e.url+path, rd)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Idempotency-Key", "test-"+strconv.Itoa(rand.Int()))
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer res.Body.Close()
	data, _ := io.ReadAll(res.Body)
	if res.StatusCode >= 300 {
		e.t.Fatalf("%s %s: %d %s", method, path, res.StatusCode, data)
	}
	if out != nil {
		if err := json.Unmarshal(data, out); err != nil {
			e.t.Fatal(err)
		}
	}
}

// A push must never undo what someone changed outside Git.
func TestPushKeepsChangesMadeElsewhere(t *testing.T) {
	e := setup(t)
	e.write("posts/hello.md", body)
	e.commit("first")
	if out, err := e.push(token, "owned_blog"); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	e.editElsewhere("Fixed in the editor")

	out, err := e.push(token, "owned_blog")
	if err == nil {
		t.Fatalf("published over a newer version:\n%s", out)
	}
	has(t, out, "posts/hello.md  unchanged", "not published: the post has a newer version")

	e.write("posts/hello.md", body+"\nChanged in Git too.\n")
	e.commit("edit")
	out, err = e.push(token, "owned_blog")
	if err == nil {
		t.Fatalf("no conflict reported:\n%s", out)
	}
	has(t, out, "posts/hello.md  conflict")
	if strings.Contains(out, "published to") {
		t.Fatalf("published despite the conflict:\n%s", out)
	}
}

func TestPushThroughAMergeAndAShallowClone(t *testing.T) {
	e := setup(t)
	e.write("posts/hello.md", body)
	e.commit("first")
	e.git("checkout", "-q", "-b", "draft")
	e.write("posts/branch.md", "---\ntitle: From a branch\n---\nWritten aside.\n")
	e.commit("on a branch")
	e.git("checkout", "-q", "main")
	e.clock++
	e.git("merge", "-q", "--no-ff", "-m", "merge", "draft")
	out, err := e.push(token)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	has(t, out, "posts/branch.md  new post", "posts/hello.md  new post")

	shallow := t.TempDir()
	if o, err := exec.Command("git", "clone", "-q", "--depth=1", "file://"+e.repo, shallow).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, o)
	}
	err = gitpush.Push(context.Background(), gitpush.Options{Dir: shallow, Paths: []string{"posts"}, DryRun: true, Out: io.Discard})
	if err == nil || !strings.Contains(err.Error(), "fetch-depth: 0") {
		t.Fatal(err)
	}
}
