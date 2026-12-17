package gitpush

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"
)

// file is one Markdown file as committed at HEAD.
type file struct {
	Path string // from the repository root
	// Key names the file for as long as it lives: the path it was added at and
	// when. It stays the same across renames, which a path alone would not.
	Key    string
	Commit string    // last commit that touched it
	Time   time.Time // when that commit was made
	Body   []byte
}

func git(ctx context.Context, dir string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir, "-c", "log.showSignature=false"}, args...)...)
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("git %s: %w: %s", args[0], err, strings.TrimSpace(errOut.String()))
	}
	return out.Bytes(), nil
}

type history struct {
	key, commit string
	at          time.Time
}

// readHistory follows every file along the first-parent line, so a merged
// branch counts from the moment it was merged.
func readHistory(ctx context.Context, root string) (map[string]history, error) {
	out, err := git(ctx, root, "log", "--first-parent", "--reverse", "-M", "--diff-merges=first-parent",
		"--name-status", "-z", "--format=%x01%H %ct %at", "HEAD")
	if err != nil {
		return nil, err
	}
	files := map[string]history{}
	var commit, authored string
	var at time.Time
	parts := strings.Split(string(out), "\x00")
	for i := 0; i < len(parts); i++ {
		p := strings.TrimLeft(parts[i], "\n")
		if head, ok := strings.CutPrefix(p, "\x01"); ok {
			f := strings.Fields(head)
			if len(f) != 3 {
				return nil, fmt.Errorf("git log: unexpected commit line %q", head)
			}
			sec, err := strconv.ParseInt(f[1], 10, 64)
			if err != nil {
				return nil, err
			}
			commit, at, authored = f[0], time.Unix(sec, 0).UTC(), f[2]
			continue
		}
		if p == "" || i+1 >= len(parts) {
			continue
		}
		i++
		name := parts[i]
		switch p[0] {
		case 'A':
			files[name] = history{key: fileKey(name, authored), commit: commit, at: at}
		case 'D':
			delete(files, name)
		case 'R', 'C':
			if i+1 >= len(parts) {
				return nil, errors.New("git log: rename without a new name")
			}
			i++
			h, ok := files[name]
			if !ok {
				h.key = fileKey(name, authored)
			}
			delete(files, name)
			h.commit, h.at = commit, at
			files[parts[i]] = h
		default:
			h := files[name]
			h.commit, h.at = commit, at
			files[name] = h
		}
	}
	return files, nil
}

// fileKey uses the author time, which a rebase keeps.
func fileKey(path, authored string) string {
	k := path + "@" + authored
	if len(k) <= 200 {
		return k
	}
	sum := sha256.Sum256([]byte(k))
	return hex.EncodeToString(sum[:])
}

// repository reads the Markdown files under paths as committed at HEAD.
func repository(ctx context.Context, dir string, paths []string) (files []file, uncommitted bool, err error) {
	out, err := git(ctx, dir, "rev-parse", "--show-toplevel", "--is-shallow-repository")
	if err != nil {
		return nil, false, err
	}
	root, shallow, _ := strings.Cut(strings.TrimSpace(string(out)), "\n")
	if shallow != "false" {
		return nil, false, errors.New("this is a shallow clone, so renames cannot be followed; fetch the full history (actions/checkout: fetch-depth: 0)")
	}
	listed, err := git(ctx, dir, append([]string{"ls-tree", "-r", "-z", "--name-only", "--full-name", "HEAD", "--"}, paths...)...)
	if err != nil {
		return nil, false, err
	}
	hist, err := readHistory(ctx, root)
	if err != nil {
		return nil, false, err
	}
	for _, name := range strings.Split(string(listed), "\x00") {
		low := strings.ToLower(name)
		if !strings.HasSuffix(low, ".md") && !strings.HasSuffix(low, ".markdown") {
			continue
		}
		h, ok := hist[name]
		if !ok || h.key == "" {
			return nil, false, fmt.Errorf("%s: not found in the history of HEAD", name)
		}
		body, err := git(ctx, root, "cat-file", "blob", "HEAD:"+name)
		if err != nil {
			return nil, false, err
		}
		files = append(files, file{Path: name, Key: h.key, Commit: h.commit, Time: h.at, Body: body})
	}
	slices.SortFunc(files, func(a, b file) int { return strings.Compare(a.Path, b.Path) })
	status, err := git(ctx, dir, append([]string{"status", "--porcelain", "--"}, paths...)...)
	if err != nil {
		return nil, false, err
	}
	return files, len(status) > 0, nil
}

// origin names the repository from its "origin" remote. Credentials in the URL
// are never read out.
func origin(ctx context.Context, dir string) (provider, account string, err error) {
	out, err := git(ctx, dir, "remote", "get-url", "origin")
	if err != nil {
		return "", "", errors.New("no origin remote; pass --repo owner/name")
	}
	raw := strings.TrimSpace(string(out))
	if !strings.Contains(raw, "://") { // git@host:owner/name
		host, path, ok := strings.Cut(raw, ":")
		if !ok {
			return "", "", errors.New("the origin remote is not on a Git host; pass --repo owner/name")
		}
		raw = "ssh://" + host + "/" + path
	}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" {
		return "", "", errors.New("the origin remote is not on a Git host; pass --repo owner/name")
	}
	provider = u.Hostname()
	if provider == "github.com" {
		provider = "github"
	}
	account = strings.TrimSuffix(strings.Trim(u.Path, "/"), ".git")
	return provider, account, nil
}
