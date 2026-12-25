// Package newsletter sends confirmation and new-post emails and keeps the
// subscriber list for the owner.
package newsletter

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net"
	"net/mail"
	"net/smtp"
	"net/textproto"
	"strings"
	"time"
)

// Message is one email. Unsubscribe, if set, becomes the mail program's own
// unsubscribe button.
type Message struct {
	To, Subject, Text, HTML, Unsubscribe string
	// FromName and ReplyTo, if set, replace the server's own. The address it is
	// sent from never changes: that is the one the mail provider has checked.
	FromName, ReplyTo string
}

// Mailer delivers one message.
type Mailer interface {
	Send(ctx context.Context, m Message) error
}

// SMTP sends through a mail provider. TLS is required except to this machine.
type SMTP struct {
	Host, Port, Username, Password string
	From                           mail.Address
}

// SMTPFromEnv reads HCI_SMTP_* and HCI_MAIL_FROM. ok is false when mail is not set up.
func SMTPFromEnv(getenv func(string) string) (s SMTP, ok bool, err error) {
	s = SMTP{Host: getenv("HCI_SMTP_HOST"), Port: getenv("HCI_SMTP_PORT"), Username: getenv("HCI_SMTP_USERNAME"), Password: getenv("HCI_SMTP_PASSWORD")}
	if s.Host == "" {
		return s, false, nil
	}
	if s.Port == "" {
		s.Port = "587"
	}
	from, err := mail.ParseAddress(getenv("HCI_MAIL_FROM"))
	if err != nil {
		return s, false, errors.New("HCI_MAIL_FROM: must be an address such as Name <posts@example.com>")
	}
	s.From = *from
	return s, true, nil
}

func (s SMTP) Send(ctx context.Context, m Message) error {
	raw, err := s.compose(m)
	if err != nil {
		return &SendError{Kind: Reader, Said: "the address or the email is not valid"}
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", net.JoinHostPort(s.Host, s.Port))
	if err != nil {
		return failed(Reach, err)
	}
	deadline, _ := ctx.Deadline()
	_ = conn.SetDeadline(deadline)
	secure := &tls.Config{ServerName: s.Host, MinVersion: tls.VersionTLS12}
	if s.Port == "465" {
		conn = tls.Client(conn, secure)
	}
	c, err := smtp.NewClient(conn, s.Host)
	if err != nil {
		_ = conn.Close()
		return failed(Reach, err)
	}
	defer c.Close()
	if s.Port != "465" {
		if ok, _ := c.Extension("STARTTLS"); ok {
			if err := c.StartTLS(secure); err != nil {
				return failed(Reach, err)
			}
		} else if s.Host != "localhost" && s.Host != "127.0.0.1" {
			return &SendError{Kind: Reach, Said: "the mail server does not offer TLS"}
		}
	}
	if s.Username != "" {
		if err := c.Auth(smtp.PlainAuth("", s.Username, s.Password, s.Host)); err != nil {
			return failed(Login, err)
		}
	}
	if err := c.Mail(s.From.Address); err != nil {
		return failed(From, err)
	}
	if err := c.Rcpt(m.To); err != nil {
		return failed(Reader, err)
	}
	w, err := c.Data()
	if err != nil {
		return failed(Refused, err)
	}
	if _, err := w.Write(raw); err != nil {
		return failed(Refused, err)
	}
	if err := w.Close(); err != nil {
		return failed(Refused, err)
	}
	_ = c.Quit() // the message is already accepted
	return nil
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

func (s SMTP) compose(m Message) ([]byte, error) {
	if strings.ContainsAny(m.To+m.Unsubscribe+m.ReplyTo, "\r\n") {
		return nil, errors.New("newsletter: invalid address")
	}
	var b bytes.Buffer
	header := func(k, v string) { fmt.Fprintf(&b, "%s: %s\r\n", k, v) }
	from := s.From
	if m.FromName != "" {
		from.Name = oneLine(m.FromName)
	}
	header("From", from.String())
	if m.ReplyTo != "" {
		header("Reply-To", (&mail.Address{Address: m.ReplyTo}).String())
	}
	header("To", m.To)
	header("Subject", mime.QEncoding.Encode("utf-8", oneLine(m.Subject)))
	header("Date", time.Now().UTC().Format(time.RFC1123Z))
	header("MIME-Version", "1.0")
	if m.Unsubscribe != "" {
		header("List-Unsubscribe", "<"+m.Unsubscribe+">")
		header("List-Unsubscribe-Post", "List-Unsubscribe=One-Click")
	}
	mw := multipart.NewWriter(&b)
	header("Content-Type", `multipart/alternative; boundary="`+mw.Boundary()+`"`)
	b.WriteString("\r\n")
	for _, part := range []struct{ kind, body string }{{"text/plain", m.Text}, {"text/html", m.HTML}} {
		if part.body == "" {
			continue
		}
		pw, err := mw.CreatePart(textproto.MIMEHeader{"Content-Type": {part.kind + "; charset=utf-8"}, "Content-Transfer-Encoding": {"quoted-printable"}})
		if err != nil {
			return nil, err
		}
		q := quotedprintable.NewWriter(pw)
		if _, err := q.Write([]byte(part.body)); err != nil {
			return nil, err
		}
		if err := q.Close(); err != nil {
			return nil, err
		}
	}
	if err := mw.Close(); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}
