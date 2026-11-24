package digest

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/smtp"
	"strconv"
	"strings"
	"time"
)

const defaultSMTPDialTimeout = 10 * time.Second

// SMTPMailer delivers emails over SMTP with optional STARTTLS and PLAIN authentication.
type SMTPMailer struct {
	Host     string
	Port     int
	Username string
	Password string
	From     string
	Now      func() time.Time
}

// Send formats msg as CRLF MIME and sends it via SMTP, returning the generated Message-ID.
func (m *SMTPMailer) Send(ctx context.Context, msg Message) (string, error) {
	if m == nil {
		return "", errors.New("digest: smtp mailer is nil")
	}
	host := strings.TrimSpace(m.Host)
	if host == "" {
		return "", errors.New("digest: smtp host is required")
	}
	port := m.Port
	if port <= 0 {
		port = 587
	}

	nowFn := m.Now
	if nowFn == nil {
		nowFn = time.Now
	}

	_, fromAddr, err := validateEmailHeader("from", m.From)
	if err != nil {
		return "", err
	}
	_, toAddr, err := validateEmailHeader("to", msg.To)
	if err != nil {
		return "", err
	}

	rawMIME, msgID, err := BuildMIME(m.From, msg, nowFn())
	if err != nil {
		return "", err
	}

	addr := net.JoinHostPort(host, strconv.Itoa(port))
	dialer := net.Dialer{Timeout: defaultSMTPDialTimeout}
	conn, err := dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		return "", fmt.Errorf("smtp dial %s: %w", addr, err)
	}
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	}

	client, err := smtp.NewClient(conn, host)
	if err != nil {
		_ = conn.Close()
		return "", fmt.Errorf("smtp client %s: %w", addr, err)
	}
	closed := false
	defer func() {
		if !closed {
			_ = client.Close()
		}
	}()

	if ok, _ := client.Extension("STARTTLS"); ok {
		tlsCfg := &tls.Config{
			ServerName: host,
			MinVersion: tls.VersionTLS12,
		}
		if err := client.StartTLS(tlsCfg); err != nil {
			return "", fmt.Errorf("smtp starttls: %w", err)
		}
	}

	if m.Username != "" {
		auth := smtp.PlainAuth("", m.Username, m.Password, host)
		if err := client.Auth(auth); err != nil {
			return "", fmt.Errorf("smtp auth: %w", err)
		}
	}

	if err := client.Mail(fromAddr); err != nil {
		return "", fmt.Errorf("smtp mail from: %w", err)
	}
	if err := client.Rcpt(toAddr); err != nil {
		return "", fmt.Errorf("smtp rcpt to: %w", err)
	}

	wc, err := client.Data()
	if err != nil {
		return "", fmt.Errorf("smtp data: %w", err)
	}
	if _, err := wc.Write(rawMIME); err != nil {
		_ = wc.Close()
		return "", fmt.Errorf("smtp write body: %w", err)
	}
	if err := wc.Close(); err != nil {
		return "", fmt.Errorf("smtp finish body: %w", err)
	}

	if err := client.Quit(); err != nil {
		return "", fmt.Errorf("smtp quit: %w", err)
	}
	closed = true
	return msgID, nil
}
