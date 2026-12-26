package identity

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"mime/quotedprintable"
	"net"
	"net/smtp"
	"net/textproto"
	"strconv"
	"strings"
	"time"
)

const (
	smtpTimeout = 20 * time.Second
	smtpsPort   = 465
)

// SMTPMailer hands each email to one mail server, and never over a connection
// that is not encrypted, except to this machine.
type SMTPMailer struct {
	Host string
	Port int
	// Username is empty for a server that asks for none. Password must never be
	// logged.
	Username, Password string
	From               string

	Clock Clock

	// Replaced by tests; the system's own when nil.
	tls  *tls.Config
	dial func(ctx context.Context, network, addr string) (net.Conn, error)
}

func (m *SMTPMailer) Send(ctx context.Context, msg Message) error {
	ctx, cancel := context.WithTimeout(ctx, smtpTimeout)
	defer cancel()
	dial := m.dial
	if dial == nil {
		dial = (&net.Dialer{}).DialContext
	}
	conn, err := dial(ctx, "tcp", net.JoinHostPort(m.Host, strconv.Itoa(m.Port)))
	if err != nil {
		return fmt.Errorf("connecting to the mail server: %w", err)
	}
	defer func() { _ = conn.Close() }()
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}
	config := m.tls.Clone()
	if config == nil {
		config = &tls.Config{}
	}
	config.ServerName = m.Host

	encrypted := m.Port == smtpsPort
	if encrypted {
		conn = tls.Client(conn, config)
	}
	c, err := smtp.NewClient(conn, m.Host)
	if err != nil {
		return smtpError("greeting", err)
	}
	if !encrypted {
		if ok, _ := c.Extension("STARTTLS"); ok {
			if err := c.StartTLS(config); err != nil {
				return smtpError("STARTTLS", err)
			}
		} else if !isLocalhost(m.Host) {
			return errors.New("the mail server offers no encryption")
		}
	}
	if m.Username != "" {
		if err := c.Auth(smtp.PlainAuth("", m.Username, m.Password, m.Host)); err != nil {
			return smtpError("signing in to the mail server", err)
		}
	}
	if err := c.Mail(m.From); err != nil {
		return smtpError("MAIL", err)
	}
	if err := c.Rcpt(msg.To); err != nil {
		return smtpError("RCPT", err)
	}
	w, err := c.Data()
	if err != nil {
		return smtpError("DATA", err)
	}
	if _, err := w.Write(m.compose(msg)); err != nil {
		return smtpError("sending the message", err)
	}
	if err := w.Close(); err != nil {
		return smtpError("sending the message", err)
	}
	// The server has taken it: a failed goodbye must not have it sent again.
	_ = c.Quit()
	return nil
}

// compose writes the headers by hand. Every value in one is ours or has been
// through ParseEmail, so none can hold a line break.
func (m *SMTPMailer) compose(msg Message) []byte {
	var b bytes.Buffer
	_, host, _ := strings.Cut(m.From, "@")
	for _, h := range [][2]string{
		{"From", "Sillgrove <" + m.From + ">"},
		{"To", msg.To},
		{"Subject", msg.Subject},
		{"Date", m.Clock.Now().Format(time.RFC1123Z)},
		{"Message-ID", "<" + newToken() + "@" + host + ">"},
		{"Auto-Submitted", "auto-generated"},
		{"MIME-Version", "1.0"},
		{"Content-Type", "text/plain; charset=utf-8"},
		{"Content-Transfer-Encoding", "quoted-printable"},
	} {
		b.WriteString(h[0] + ": " + h[1] + "\r\n")
	}
	b.WriteString("\r\n")
	q := quotedprintable.NewWriter(&b)
	_, _ = q.Write([]byte(msg.Body))
	_ = q.Close()
	return b.Bytes()
}

// smtpError keeps the stage and the server's code. The server's own words often
// quote the address, which must not reach a log.
func smtpError(stage string, err error) error {
	var said *textproto.Error
	if errors.As(err, &said) {
		return fmt.Errorf("%s: the mail server answered %d", stage, said.Code)
	}
	return fmt.Errorf("%s: %w", stage, err)
}

func isLocalhost(host string) bool {
	return host == "localhost" || host == "127.0.0.1" || host == "::1"
}
