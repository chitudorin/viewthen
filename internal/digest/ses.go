package digest

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/sesv2"
	"github.com/aws/aws-sdk-go-v2/service/sesv2/types"
)

// SESAPI captures the subset of the AWS SES v2 client used by SESv2Mailer.
type SESAPI interface {
	SendEmail(ctx context.Context, params *sesv2.SendEmailInput, optFns ...func(*sesv2.Options)) (*sesv2.SendEmailOutput, error)
}

// SESv2Mailer delivers raw MIME digests through Amazon SES v2.
type SESv2Mailer struct {
	client SESAPI
	from   string
	now    func() time.Time
}

// NewSESv2Mailer loads default AWS credentials for region and constructs an SESv2Mailer.
func NewSESv2Mailer(ctx context.Context, region, from string) (*SESv2Mailer, error) {
	region = strings.TrimSpace(region)
	if region == "" {
		return nil, errors.New("digest: aws region is required")
	}
	awsCfg, err := awsconfig.LoadDefaultConfig(ctx, awsconfig.WithRegion(region))
	if err != nil {
		return nil, fmt.Errorf("load aws config: %w", err)
	}
	return NewSESv2MailerWithClient(sesv2.NewFromConfig(awsCfg), from)
}

// NewSESv2MailerWithClient constructs an SESv2Mailer using an explicit SESAPI client.
func NewSESv2MailerWithClient(client SESAPI, from string) (*SESv2Mailer, error) {
	if client == nil {
		return nil, errors.New("digest: ses client is required")
	}
	if _, _, err := validateEmailHeader("from", from); err != nil {
		return nil, err
	}
	return &SESv2Mailer{
		client: client,
		from:   from,
		now:    time.Now,
	}, nil
}

// Send formats msg as raw MIME (preserving RFC 8058 List-Unsubscribe headers) and calls SES SendEmail.
func (m *SESv2Mailer) Send(ctx context.Context, msg Message) (string, error) {
	if m == nil || m.client == nil {
		return "", errors.New("digest: ses mailer is nil")
	}
	nowFn := m.now
	if nowFn == nil {
		nowFn = time.Now
	}

	rawMIME, _, err := BuildMIME(m.from, msg, nowFn())
	if err != nil {
		return "", err
	}

	out, err := m.client.SendEmail(ctx, &sesv2.SendEmailInput{
		Content: &types.EmailContent{
			Raw: &types.RawMessage{
				Data: rawMIME,
			},
		},
	})
	if err != nil {
		return "", fmt.Errorf("ses send email: %w", err)
	}
	if out == nil {
		return "", nil
	}
	return aws.ToString(out.MessageId), nil
}
