package digest

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/mail"
	"net/textproto"
	"strings"
	"time"
)

// Message represents a single outbound email digest message.
type Message struct {
	To             string
	Subject        string
	HTMLBody       string
	TextBody       string
	UnsubscribeURL string
}

// Mailer delivers rendered email messages via an email transport (SMTP or Amazon SES v2).
type Mailer interface {
	Send(ctx context.Context, msg Message) (providerMessageID string, err error)
}

// BuildMIME builds an RFC 5322 + RFC 8058 CRLF-delimited multipart/alternative MIME message
// and returns the raw bytes along with the generated Message-ID.
func BuildMIME(from string, msg Message, now time.Time) ([]byte, string, error) {
	fromHeader, fromEmail, err := validateEmailHeader("from", from)
	if err != nil {
		return nil, "", err
	}
	toHeader, _, err := validateEmailHeader("to", msg.To)
	if err != nil {
		return nil, "", err
	}

	unsubURL := strings.TrimSpace(msg.UnsubscribeURL)
	if unsubURL != "" {
		if strings.ContainsAny(unsubURL, "\r\n\x00<>") {
			return nil, "", errors.New("digest: unsubscribe URL contains invalid header characters")
		}
	}

	if now.IsZero() {
		now = time.Now()
	}
	nowUTC := now.UTC()

	msgID, err := generateMessageID(fromEmail, nowUTC)
	if err != nil {
		return nil, "", err
	}

	var bodyBuf bytes.Buffer
	mw := multipart.NewWriter(&bodyBuf)
	boundary := mw.Boundary()

	// text/plain part first, then text/html (RFC 2046 §5.1.4).
	textHeader := textproto.MIMEHeader{}
	textHeader.Set("Content-Type", `text/plain; charset="utf-8"`)
	textHeader.Set("Content-Transfer-Encoding", "quoted-printable")
	textPart, err := mw.CreatePart(textHeader)
	if err != nil {
		return nil, "", fmt.Errorf("create text/plain part: %w", err)
	}
	if err := writeQuotedPrintable(textPart, msg.TextBody); err != nil {
		return nil, "", fmt.Errorf("encode text/plain part: %w", err)
	}

	htmlHeader := textproto.MIMEHeader{}
	htmlHeader.Set("Content-Type", `text/html; charset="utf-8"`)
	htmlHeader.Set("Content-Transfer-Encoding", "quoted-printable")
	htmlPart, err := mw.CreatePart(htmlHeader)
	if err != nil {
		return nil, "", fmt.Errorf("create text/html part: %w", err)
	}
	if err := writeQuotedPrintable(htmlPart, msg.HTMLBody); err != nil {
		return nil, "", fmt.Errorf("encode text/html part: %w", err)
	}

	if err := mw.Close(); err != nil {
		return nil, "", fmt.Errorf("close multipart writer: %w", err)
	}

	subject := sanitizeHeaderValue(msg.Subject)
	if subject == "" {
		subject = "Your ViewThen daily digest"
	}
	encodedSubject := mime.QEncoding.Encode("utf-8", subject)

	var out bytes.Buffer
	writeHeader := func(name, value string) {
		out.WriteString(name)
		out.WriteString(": ")
		out.WriteString(value)
		out.WriteString("\r\n")
	}

	writeHeader("From", fromHeader)
	writeHeader("To", toHeader)
	writeHeader("Subject", encodedSubject)
	writeHeader("Date", nowUTC.Format(time.RFC1123Z))
	writeHeader("Message-ID", msgID)
	writeHeader("MIME-Version", "1.0")
	if unsubURL != "" {
		writeHeader("List-Unsubscribe", "<"+unsubURL+">")
		writeHeader("List-Unsubscribe-Post", "List-Unsubscribe=One-Click")
	}
	writeHeader("Content-Type", fmt.Sprintf(`multipart/alternative; boundary="%s"`, boundary))
	out.WriteString("\r\n")
	out.Write(bodyBuf.Bytes())

	return out.Bytes(), msgID, nil
}

func validateEmailHeader(field, raw string) (formatted string, envelopeAddr string, err error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", "", fmt.Errorf("digest: %s address is required", field)
	}
	if strings.ContainsAny(raw, "\r\n\x00") {
		return "", "", fmt.Errorf("digest: %s address contains invalid header characters", field)
	}
	addr, parseErr := mail.ParseAddress(trimmed)
	if parseErr != nil || strings.TrimSpace(addr.Address) == "" {
		return "", "", fmt.Errorf("digest: invalid %s address %q", field, raw)
	}
	if strings.ContainsAny(addr.Address, "\r\n\x00") || strings.ContainsAny(addr.Name, "\r\n\x00") {
		return "", "", fmt.Errorf("digest: %s address contains invalid header characters", field)
	}
	return addr.String(), addr.Address, nil
}

func writeQuotedPrintable(dst interface{ Write([]byte) (int, error) }, body string) error {
	qp := quotedprintable.NewWriter(dst)
	if _, err := qp.Write([]byte(body)); err != nil {
		_ = qp.Close()
		return err
	}
	return qp.Close()
}

func generateMessageID(fromEmail string, now time.Time) (string, error) {
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("generate message id: %w", err)
	}
	domain := "viewthen.local"
	if at := strings.LastIndexByte(fromEmail, '@'); at >= 0 && at+1 < len(fromEmail) {
		domain = fromEmail[at+1:]
	}
	return fmt.Sprintf("<%d.%s@%s>", now.UnixNano(), hex.EncodeToString(b[:]), domain), nil
}
