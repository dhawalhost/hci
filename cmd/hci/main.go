// Command hci works with HCI from a terminal or a CI job.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/dhawalhost/hci/internal/gitpush"
	"github.com/dhawalhost/hci/internal/version"
)

const usage = `usage: hci push [flags] <folder or file>...
       hci plugin test [flags] <plugin address>

push sends the committed Markdown files to HCI. HCI_API_URL (default
http://127.0.0.1:8081) says where, HCI_TOKEN who you are.

plugin test checks a plugin you are building the way HCI would use it.
HCI_PLUGIN_SECRET is the signing secret HCI showed when you installed it.`

type list []string

func (l *list) String() string     { return strings.Join(*l, ",") }
func (l *list) Set(v string) error { *l = append(*l, v); return nil }

func main() {
	if len(os.Args) >= 2 && os.Args[1] == "version" {
		fmt.Println("hci", version.String())
		return
	}
	if len(os.Args) >= 2 && os.Args[1] == "plugin" {
		os.Exit(pluginCommand(os.Args[2:]))
	}
	if len(os.Args) < 2 || os.Args[1] != "push" {
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
	o := gitpush.Options{Dir: ".", Out: os.Stdout, API: os.Getenv("HCI_API_URL"), Token: os.Getenv("HCI_TOKEN")}
	if o.API == "" {
		o.API = "http://127.0.0.1:8081"
	}
	fs := flag.NewFlagSet("push", flag.ExitOnError)
	fs.Usage = func() {
		fmt.Fprintln(os.Stderr, usage)
		fs.PrintDefaults()
	}
	var publish list
	fs.Var(&publish, "publish", "publish to this destination (owned_blog, devto or an id); repeatable")
	fs.StringVar(&o.Repo, "repo", "", "repository as owner/name (default: from the origin remote)")
	fs.BoolVar(&o.DryRun, "dry-run", false, "list what would be sent, and send nothing")
	fs.DurationVar(&o.Wait, "wait", 2*time.Minute, "how long to wait for one publication")
	_ = fs.Parse(os.Args[2:])
	o.Publish, o.Paths = publish, fs.Args()
	for _, p := range o.Paths {
		if strings.HasPrefix(p, "-") {
			fmt.Fprintln(os.Stderr, "flags go before the paths:", p)
			os.Exit(2)
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := gitpush.Push(ctx, o); err != nil {
		if !errors.Is(err, gitpush.ErrFailed) {
			fmt.Fprintln(os.Stderr, "error:", err)
		}
		os.Exit(1)
	}
}
