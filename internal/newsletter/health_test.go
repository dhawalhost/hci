package newsletter_test

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"net/mail"
	"strings"
	"testing"

	"github.com/dhawalhost/hci/internal/newsletter"
)

// refusing is a mail server that says no to one command.
func refusing(t *testing.T, command, answer string) newsletter.SMTP {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		c, err := l.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		say := func(s string) { _, _ = io.WriteString(c, s+"\r\n") }
		say("220 test")
		for r := bufio.NewReader(c); ; {
			line, err := r.ReadString('\n')
			switch {
			case err != nil:
				return
			case strings.HasPrefix(line, command):
				if answer == "" {
					return // hangs up
				}
				say(answer)
			case strings.HasPrefix(line, "EHLO"):
				say("250-test")
				say("250 AUTH PLAIN")
			case strings.HasPrefix(line, "AUTH"):
				say("235 ok")
			case strings.HasPrefix(line, "DATA"):
				say("354 go")
			default:
				say("250 ok")
			}
		}
	}()
	host, port, _ := net.SplitHostPort(l.Addr().String())
	return newsletter.SMTP{Host: host, Port: port, Username: "u", Password: "the-secret-key", From: mail.Address{Address: "posts@example.com"}}
}

func TestWhyAnEmailFails(t *testing.T) {
	for _, c := range []struct{ command, answer, kind, said string }{
		{"AUTH", "535 Authentication credentials invalid", newsletter.Login, "535 Authentication credentials invalid"},
		{"MAIL", "550 <posts@example.com> is not verified", newsletter.From, "550 <(address)> is not verified"},
		{"RCPT", "550 no mailbox r@example.com here", newsletter.Reader, "550 no mailbox (address) here"},
		{"DATA", "554 too many today", newsletter.Refused, "554 too many today"},
		{"AUTH", "", newsletter.Reach, ""},
	} {
		err := refusing(t, c.command, c.answer).Send(context.Background(), newsletter.Message{To: "r@example.com", Subject: "x", Text: "x"})
		var e *newsletter.SendError
		if !errors.As(err, &e) || e.Kind != c.kind || c.said != "" && e.Said != c.said {
			t.Errorf("%s %q: got %v", c.command, c.answer, err)
		}
		if err != nil && (strings.Contains(err.Error(), "example.com") || strings.Contains(err.Error(), "secret")) {
			t.Errorf("tells too much: %v", err)
		}
	}
	gone := newsletter.SMTP{Host: "127.0.0.1", Port: "1", From: mail.Address{Address: "posts@example.com"}}
	var e *newsletter.SendError
	if err := gone.Send(context.Background(), newsletter.Message{To: "r@example.com"}); !errors.As(err, &e) || e.Kind != newsletter.Reach {
		t.Errorf("no server: %v", err)
	}
}
