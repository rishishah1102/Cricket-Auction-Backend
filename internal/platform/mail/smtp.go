package mail

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"mime"
	"mime/quotedprintable"
	"net"
	nmail "net/mail"
	"net/smtp"
	"net/textproto"
	"strconv"
	"strings"
	"time"

	"github.com/rishishah1102/Cricket-Auction-Backend/internal/apperr"
)

type smtpMailer struct {
	host           string
	port           int
	user, pass     string
	from, fromName string
}

// NewSMTP sends over SMTP. Port 465 uses implicit TLS, others use STARTTLS.
func NewSMTP(host string, port int, user, pass, from, fromName string) Mailer {
	return &smtpMailer{host: host, port: port, user: user, pass: pass, from: from, fromName: fromName}
}

func (s *smtpMailer) Send(ctx context.Context, m Message) error {
	ctx, cancel := context.WithTimeout(ctx, SendTimeout)
	defer cancel()
	if err := s.send(ctx, m); err != nil {
		return apperr.Upstream("email", fmt.Errorf("smtp: %w", err))
	}
	return nil
}

func (s *smtpMailer) send(ctx context.Context, m Message) error {
	for _, v := range []string{m.To, s.from, s.fromName} {
		if hasCRLF(v) {
			return fmt.Errorf("invalid address")
		}
	}
	for _, v := range []string{m.To, s.from} {
		a, err := nmail.ParseAddress(v)
		if err != nil || a.Address != v {
			return fmt.Errorf("invalid address")
		}
	}
	body, err := s.build(m)
	if err != nil {
		return fmt.Errorf("build message: %w", err)
	}
	addr := net.JoinHostPort(s.host, strconv.Itoa(s.port))
	tlsCfg := &tls.Config{ServerName: s.host, MinVersion: tls.VersionTLS12}

	var conn net.Conn
	if s.port == 465 {
		conn, err = (&tls.Dialer{Config: tlsCfg}).DialContext(ctx, "tcp", addr)
	} else {
		conn, err = (&net.Dialer{}).DialContext(ctx, "tcp", addr)
	}
	if err != nil {
		return fmt.Errorf("dial: %w", err)
	}
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	}
	// Closing the conn on cancellation unblocks any in-flight read or write.
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()

	c, err := smtp.NewClient(conn, s.host)
	if err != nil {
		_ = conn.Close()
		return fmt.Errorf("greeting: %w", err)
	}
	defer c.Close()

	if s.port != 465 {
		if ok, _ := c.Extension("STARTTLS"); !ok {
			return fmt.Errorf("server does not support STARTTLS")
		}
		if err := c.StartTLS(tlsCfg); err != nil {
			return fmt.Errorf("starttls: %w", err)
		}
	}
	if s.user != "" {
		if err := c.Auth(smtp.PlainAuth("", s.user, s.pass, s.host)); err != nil {
			return fmt.Errorf("auth: %w", err)
		}
	}
	if err := c.Mail(s.from); err != nil {
		return protoErr("mail from", err)
	}
	if err := c.Rcpt(m.To); err != nil {
		return protoErr("rcpt", err)
	}
	w, err := c.Data()
	if err != nil {
		return fmt.Errorf("data: %w", err)
	}
	if _, err := w.Write(body); err != nil {
		return fmt.Errorf("write: %w", err)
	}
	if err := w.Close(); err != nil {
		return fmt.Errorf("end data: %w", err)
	}
	return c.Quit()
}

func hasCRLF(v string) bool { return strings.ContainsAny(v, "\r\n") }

// protoErr keeps only the SMTP reply code: server text often echoes the
// recipient address, which must not reach logs unmasked.
func protoErr(stage string, err error) error {
	var te *textproto.Error
	if errors.As(err, &te) {
		return fmt.Errorf("%s rejected (code %d)", stage, te.Code)
	}
	return fmt.Errorf("%s failed", stage)
}

func (s *smtpMailer) build(m Message) ([]byte, error) {
	const boundary = "cric-auction-alt"
	var idRand [12]byte
	if _, err := rand.Read(idRand[:]); err != nil {
		return nil, err
	}
	domain := "localhost"
	if at := strings.LastIndexByte(s.from, '@'); at >= 0 && at < len(s.from)-1 {
		domain = s.from[at+1:]
	}
	from := (&nmail.Address{Name: s.fromName, Address: s.from}).String()
	subject := mime.QEncoding.Encode("utf-8", strings.NewReplacer("\r", " ", "\n", " ").Replace(m.Subject))

	var b bytes.Buffer
	h := func(k, v string) { b.WriteString(k + ": " + v + "\r\n") }
	h("From", from)
	h("To", m.To)
	h("Subject", subject)
	h("Date", time.Now().UTC().Format(time.RFC1123Z))
	h("Message-ID", "<"+hex.EncodeToString(idRand[:])+"@"+domain+">")
	h("MIME-Version", "1.0")
	h("Content-Type", `multipart/alternative; boundary="`+boundary+`"`)
	b.WriteString("\r\n")
	part := func(ctype, body string) error {
		b.WriteString("--" + boundary + "\r\n")
		b.WriteString("Content-Type: " + ctype + "; charset=utf-8\r\n")
		b.WriteString("Content-Transfer-Encoding: quoted-printable\r\n\r\n")
		w := quotedprintable.NewWriter(&b)
		if _, err := w.Write([]byte(body)); err != nil {
			return err
		}
		if err := w.Close(); err != nil {
			return err
		}
		b.WriteString("\r\n")
		return nil
	}
	if err := part("text/plain", m.Text); err != nil {
		return nil, err
	}
	if err := part("text/html", m.HTML); err != nil {
		return nil, err
	}
	b.WriteString("--" + boundary + "--\r\n")
	return b.Bytes(), nil
}
