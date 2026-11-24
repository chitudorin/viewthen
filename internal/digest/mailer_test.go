package digest

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"net/textproto"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sesv2"
)

func TestBuildMIME_HeadersAndCRLFInjection(t *testing.T) {
	now := time.Date(2026, 11, 24, 15, 0, 0, 0, time.UTC)

	raw, msgID, err := BuildMIME("ViewThen <digest@viewthen.example.com>", Message{
		To:             "user@example.com",
		Subject:        "Retro\r\nSubject",
		TextBody:       "Hello plain text",
		HTMLBody:       "<p>Hello HTML</p>",
		UnsubscribeURL: "https://viewthen.example.com/digest/unsubscribe?token=tok123",
	}, now)
	if err != nil {
		t.Fatalf("BuildMIME: %v", err)
	}
	if !strings.HasPrefix(msgID, "<") || !strings.HasSuffix(msgID, "@viewthen.example.com>") {
		t.Fatalf("unexpected Message-ID %q", msgID)
	}

	s := string(raw)
	if !strings.Contains(s, "List-Unsubscribe: <https://viewthen.example.com/digest/unsubscribe?token=tok123>\r\n") {
		t.Errorf("missing List-Unsubscribe header in:\n%s", s)
	}
	if !strings.Contains(s, "List-Unsubscribe-Post: List-Unsubscribe=One-Click\r\n") {
		t.Errorf("missing List-Unsubscribe-Post header in:\n%s", s)
	}
	if !strings.Contains(s, "multipart/alternative;") {
		t.Errorf("missing multipart/alternative header")
	}
	if !strings.Contains(s, `text/plain; charset="utf-8"`) || !strings.Contains(s, `text/html; charset="utf-8"`) {
		t.Errorf("missing text/plain or text/html part")
	}

	// Reject header injection in To and From and UnsubscribeURL.
	badCases := []struct {
		name string
		from string
		msg  Message
	}{
		{"empty from", "", Message{To: "a@b.com"}},
		{"crlf from", "bad@b.com\r\nBcc: evil@b.com", Message{To: "a@b.com"}},
		{"empty to", "ok@b.com", Message{To: ""}},
		{"crlf to", "ok@b.com", Message{To: "a@b.com\nBcc: evil@b.com"}},
		{"crlf unsub", "ok@b.com", Message{To: "a@b.com", UnsubscribeURL: "https://x.com\r\nEvil: 1"}},
	}
	for _, tc := range badCases {
		if _, _, err := BuildMIME(tc.from, tc.msg, now); err == nil {
			t.Errorf("%s: expected error, got nil", tc.name)
		}
	}
}

func TestSMTPMailer_MockServerRoundTrip(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()

	type capturedSMTP struct {
		mailFrom string
		rcptTo   string
		data     string
	}
	capturedCh := make(chan capturedSMTP, 1)

	go func() {
		conn, acceptErr := ln.Accept()
		if acceptErr != nil {
			return
		}
		defer conn.Close()

		tp := textproto.NewConn(conn)
		_ = tp.PrintfLine("220 mock.smtp ESMTP")

		var capMsg capturedSMTP
		r := bufio.NewReader(conn)
		for {
			line, readErr := r.ReadString('\n')
			if readErr != nil {
				return
			}
			line = strings.TrimRight(line, "\r\n")
			upper := strings.ToUpper(line)
			switch {
			case strings.HasPrefix(upper, "EHLO"), strings.HasPrefix(upper, "HELO"):
				_ = tp.PrintfLine("250-mock.smtp")
				_ = tp.PrintfLine("250 SIZE 10485760")
			case strings.HasPrefix(upper, "MAIL FROM:"):
				capMsg.mailFrom = line
				_ = tp.PrintfLine("250 OK")
			case strings.HasPrefix(upper, "RCPT TO:"):
				capMsg.rcptTo = line
				_ = tp.PrintfLine("250 OK")
			case upper == "DATA":
				_ = tp.PrintfLine("354 End data with <CR><LF>.<CR><LF>")
				var buf bytes.Buffer
				for {
					dataLine, err := r.ReadString('\n')
					if err != nil {
						return
					}
					if dataLine == ".\r\n" || dataLine == ".\n" {
						break
					}
					buf.WriteString(dataLine)
				}
				capMsg.data = buf.String()
				_ = tp.PrintfLine("250 Queued")
			case upper == "QUIT":
				_ = tp.PrintfLine("221 Bye")
				capturedCh <- capMsg
				return
			default:
				_ = tp.PrintfLine("250 OK")
			}
		}
	}()

	host, portStr, err := net.SplitHostPort(ln.Addr().String())
	if err != nil {
		t.Fatalf("SplitHostPort: %v", err)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil {
		t.Fatalf("Atoi port: %v", err)
	}

	mailer := &SMTPMailer{
		Host: host,
		Port: port,
		From: "ViewThen <digest@viewthen.example.com>",
		Now:  func() time.Time { return time.Date(2026, 11, 24, 15, 0, 0, 0, time.UTC) },
	}

	msgID, err := mailer.Send(context.Background(), Message{
		To:             "subscriber@example.com",
		Subject:        `Channel: "Video"`,
		TextBody:       "Plain body",
		HTMLBody:       "<p>HTML body</p>",
		UnsubscribeURL: "https://viewthen.example.com/digest/unsubscribe?token=xyz",
	})
	if err != nil {
		t.Fatalf("SMTPMailer.Send: %v", err)
	}
	if msgID == "" {
		t.Fatalf("expected non-empty Message-ID")
	}

	got := <-capturedCh
	if !strings.Contains(got.mailFrom, "digest@viewthen.example.com") {
		t.Errorf("MAIL FROM = %q", got.mailFrom)
	}
	if !strings.Contains(got.rcptTo, "subscriber@example.com") {
		t.Errorf("RCPT TO = %q", got.rcptTo)
	}
	if !strings.Contains(got.data, "List-Unsubscribe-Post: List-Unsubscribe=One-Click") {
		t.Errorf("SMTP DATA missing RFC 8058 header:\n%s", got.data)
	}
}

type fakeSESClient struct {
	lastInput *sesv2.SendEmailInput
	outID     string
	err       error
}

func (f *fakeSESClient) SendEmail(_ context.Context, params *sesv2.SendEmailInput, _ ...func(*sesv2.Options)) (*sesv2.SendEmailOutput, error) {
	f.lastInput = params
	if f.err != nil {
		return nil, f.err
	}
	return &sesv2.SendEmailOutput{
		MessageId: aws.String(f.outID),
	}, nil
}

func TestSESv2Mailer_SendRawMIME(t *testing.T) {
	fake := &fakeSESClient{outID: "ses-msg-999"}
	mailer, err := NewSESv2MailerWithClient(fake, "digest@viewthen.example.com")
	if err != nil {
		t.Fatalf("NewSESv2MailerWithClient: %v", err)
	}

	id, err := mailer.Send(context.Background(), Message{
		To:             "pro@example.com",
		Subject:        "Test SES",
		TextBody:       "Text",
		HTMLBody:       "<b>HTML</b>",
		UnsubscribeURL: "https://viewthen.example.com/digest/unsubscribe?token=ses1",
	})
	if err != nil {
		t.Fatalf("SESv2Mailer.Send: %v", err)
	}
	if id != "ses-msg-999" {
		t.Fatalf("MessageId = %q, want ses-msg-999", id)
	}
	if fake.lastInput == nil || fake.lastInput.Content == nil || fake.lastInput.Content.Raw == nil {
		t.Fatalf("expected raw MIME SendEmailInput")
	}
	raw := string(fake.lastInput.Content.Raw.Data)
	if !strings.Contains(raw, "List-Unsubscribe: <https://viewthen.example.com/digest/unsubscribe?token=ses1>") {
		t.Errorf("SES raw MIME missing List-Unsubscribe:\n%s", raw)
	}

	fakeErr := &fakeSESClient{err: errors.New("ses throttled")}
	mailerErr, _ := NewSESv2MailerWithClient(fakeErr, "digest@viewthen.example.com")
	if _, err := mailerErr.Send(context.Background(), Message{To: "pro@example.com"}); err == nil {
		t.Fatalf("expected error on SES failure")
	}
}

var _ = fmt.Sprintf
