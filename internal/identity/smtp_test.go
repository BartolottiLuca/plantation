package identity

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"io"
	"mime/quotedprintable"
	"net"
	"net/http/httptest"
	"net/mail"
	"strings"
	"testing"
)

// smtpServer takes messages the way a mail server does, for example.com.
type smtpServer struct {
	cert     tls.Certificate
	roots    *x509.CertPool
	starttls bool
	// reply replaces the usual reply to a command.
	reply map[string]string
	got   []received
}

type received struct {
	encrypted  bool
	auth       string
	from, rcpt string
	data       string
}

func newSMTPServer(t *testing.T) *smtpServer {
	t.Helper()
	// httptest's certificate is good for example.com.
	web := httptest.NewTLSServer(nil)
	t.Cleanup(web.Close)
	s := &smtpServer{cert: web.TLS.Certificates[0], roots: x509.NewCertPool(), starttls: true, reply: map[string]string{}}
	s.roots.AddCert(web.Certificate())
	return s
}

func (s *smtpServer) mailer(t *testing.T, host string, port int) *SMTPMailer {
	t.Helper()
	return &SMTPMailer{
		Host: host, Port: port, Username: "user", Password: "smtp-password", From: "plants@example.com",
		Clock: &fakeClock{now: start}, tls: &tls.Config{RootCAs: s.roots},
		dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				return nil, err
			}
			done := make(chan struct{})
			t.Cleanup(func() { <-done })
			go func() {
				defer close(done)
				conn, err := ln.Accept()
				_ = ln.Close()
				if err == nil {
					s.serve(conn, port == smtpsPort)
				}
			}()
			return (&net.Dialer{}).DialContext(ctx, network, ln.Addr().String())
		},
	}
}

func (s *smtpServer) serve(conn net.Conn, encrypted bool) {
	defer func() { _ = conn.Close() }()
	config := &tls.Config{Certificates: []tls.Certificate{s.cert}}
	if encrypted {
		conn = tls.Server(conn, config)
	}
	in := bufio.NewReader(conn)
	say := func(line string) { _, _ = io.WriteString(conn, line+"\r\n") }
	m := received{encrypted: encrypted}
	say("220 ready")
	for {
		line, err := in.ReadString('\n')
		if err != nil {
			return
		}
		line = strings.TrimRight(line, "\r\n")
		verb, rest, _ := strings.Cut(line, " ")
		if reply, ok := s.reply[verb]; ok {
			say(reply)
			continue
		}
		switch verb {
		case "EHLO":
			say("250-example.com")
			if s.starttls && !m.encrypted {
				say("250-STARTTLS")
			}
			say("250 AUTH PLAIN")
		case "STARTTLS":
			say("220 go on")
			conn = tls.Server(conn, config)
			in = bufio.NewReader(conn)
			m.encrypted = true
		case "AUTH":
			raw, _ := base64.StdEncoding.DecodeString(strings.TrimPrefix(rest, "PLAIN "))
			m.auth = string(raw)
			say("235 ok")
		case "MAIL":
			m.from = rest
			say("250 ok")
		case "RCPT":
			m.rcpt = rest
			say("250 ok")
		case "DATA":
			say("354 go on")
			for {
				line, err := in.ReadString('\n')
				if err != nil {
					return
				}
				if line == ".\r\n" {
					break
				}
				m.data += strings.TrimPrefix(line, ".")
			}
			s.got = append(s.got, m)
			say("250 taken")
		case "QUIT":
			say("221 bye")
			return
		default:
			say("502 what")
		}
	}
}

func TestSMTPMailerSendsOverTLS(t *testing.T) {
	msg := Message{To: member, Subject: "Your link", Body: "Open this:\n\nhttps://plants.example.com/sign-in/link?token=" + strings.Repeat("x", 90) + "\n.\nBye — è\n"}
	for name, port := range map[string]int{"STARTTLS": 587, "TLS from the start": smtpsPort} {
		t.Run(name, func(t *testing.T) {
			s := newSMTPServer(t)
			m := s.mailer(t, "example.com", port)
			if err := m.Send(context.Background(), msg); err != nil {
				t.Fatalf("Send: %v", err)
			}
			if len(s.got) != 1 {
				t.Fatalf("the server took %d messages", len(s.got))
			}
			got := s.got[0]
			if !got.encrypted || got.auth != "\x00user\x00smtp-password" ||
				!strings.Contains(got.from, "<plants@example.com>") || !strings.Contains(got.rcpt, "<"+member+">") {
				t.Errorf("exchange = %+v", got)
			}
			parsed, err := mail.ReadMessage(strings.NewReader(got.data))
			if err != nil {
				t.Fatalf("not a message: %v\n%s", err, got.data)
			}
			if at, err := parsed.Header.Date(); err != nil || !at.Equal(start) {
				t.Errorf("Date = %v, %v; want the clock's", at, err)
			}
			if parsed.Header.Get("To") != member || parsed.Header.Get("Subject") != msg.Subject || parsed.Header.Get("Message-ID") == "" {
				t.Errorf("headers = %v", parsed.Header)
			}
			body, err := io.ReadAll(quotedprintable.NewReader(parsed.Body))
			if err != nil || strings.ReplaceAll(string(body), "\r\n", "\n") != msg.Body {
				t.Errorf("body = %q, %v; want %q", body, err, msg.Body)
			}
		})
	}
}

func TestSMTPMailerRefusesAnOpenLine(t *testing.T) {
	s := newSMTPServer(t)
	s.starttls = false
	m := s.mailer(t, "example.com", 587)
	if err := m.Send(context.Background(), Message{To: member}); err == nil || !strings.Contains(err.Error(), "no encryption") {
		t.Errorf("Send = %v, want it refused", err)
	}
	if len(s.got) != 0 {
		t.Error("the message was sent in the clear")
	}

	m = s.mailer(t, "localhost", 25)
	if err := m.Send(context.Background(), Message{To: member}); err != nil {
		t.Errorf("Send to this machine: %v", err)
	}

	untrusted := newSMTPServer(t).mailer(t, "example.org", 587)
	if err := untrusted.Send(context.Background(), Message{To: member}); err == nil {
		t.Error("a certificate for another host was accepted")
	}
}

func TestSMTPErrorsDoNotRepeatTheServer(t *testing.T) {
	for verb, reply := range map[string]string{
		"AUTH": "535 bad password smtp-password", "MAIL": "550 <" + member + "> no", "RCPT": "550 5.1.1 <" + member + "> unknown", "DATA": "554 " + member,
	} {
		s := newSMTPServer(t)
		s.reply[verb] = reply
		err := s.mailer(t, "example.com", 587).Send(context.Background(), Message{To: member})
		if err == nil || !strings.Contains(err.Error(), reply[:3]) {
			t.Errorf("%s refused: err = %v, want one with code %s", verb, err, reply[:3])
			continue
		}
		if strings.Contains(err.Error(), "@") || strings.Contains(err.Error(), "smtp-password") {
			t.Errorf("%s refused: the error repeats the server: %v", verb, err)
		}
	}
}
