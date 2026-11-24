package digest

import (
	"bytes"
	"fmt"
	htmltmpl "html/template"
	"strconv"
	"strings"
	texttmpl "text/template"
	"time"

	"github.com/chitudorin/viewthen/internal/discovery"
	"github.com/chitudorin/viewthen/internal/store"
	"github.com/chitudorin/viewthen/internal/timeproj"
)

// RenderData provides all inputs required to render an HTML + plain-text daily digest.
type RenderData struct {
	User           store.User
	Projected      timeproj.ProjectedDate
	Location       *time.Location
	AppBaseURL     string
	UnsubscribeURL string
	SettingsURL    string
	Videos         []store.FeedVideo
	Discovery      []discovery.Recommendation
	IsSample       bool
	PreviewNotice  string
}

// RenderedDigest holds the rendered subject, HTML body, plain-text body, and grouping summary.
type RenderedDigest struct {
	Subject    string
	HTMLBody   string
	TextBody   string
	VideoCount int
	Groups     []ChannelGroup
}

type emailRowView struct {
	Cells []emailGroupView
}

type emailGroupView struct {
	IsEmpty         bool
	ChannelID       string
	ChannelTitle    string
	ChannelThumbURL string
	VideoID         string
	VideoTitle      string
	WatchURL        string
	ThumbURL        string
	ExtraCount      int
	ExtraLabel      string
	MetaLine        string
}

type emailDiscoveryView struct {
	VideoID      string
	VideoTitle   string
	WatchURL     string
	ThumbURL     string
	ChannelTitle string
	Reason       string
	MetaLine     string
}

type templateModel struct {
	Subject        string
	RecipientName  string
	DateLabel      string
	PreviewNotice  string
	HasUploads     bool
	Rows           []emailRowView
	Groups         []emailGroupView
	Discovery      []emailDiscoveryView
	HasDiscovery   bool
	SettingsURL    string
	UnsubscribeURL string
}

var (
	digestHTMLTemplate = htmltmpl.Must(htmltmpl.New("digest_html").Parse(digestHTMLSource))
	digestTextTemplate = texttmpl.Must(texttmpl.New("digest_text").Parse(digestTextSource))
)

// RenderDigest renders the 2013 HTML email and clean text/plain alternative for data.
func RenderDigest(data RenderData) (RenderedDigest, error) {
	loc := data.Location
	if loc == nil {
		loc = timeproj.ParseLocation(data.User.Timezone)
	}

	groups := GroupByChannel(data.Videos)
	subject := BuildSubject(groups, len(data.Videos))

	recipientName := strings.TrimSpace(data.User.DisplayName)
	if recipientName == "" {
		recipientName = strings.TrimSpace(data.User.Email)
	}
	if recipientName == "" {
		recipientName = "there"
	}

	dateLabel := strings.TrimSpace(data.Projected.DateLabel)
	if dateLabel == "" && !data.Projected.LocalDate.IsZero() {
		dateLabel = data.Projected.LocalDate.Format("Jan 2, 2006")
	}

	baseURL := strings.TrimRight(strings.TrimSpace(data.AppBaseURL), "/")
	settingsURL := strings.TrimSpace(data.SettingsURL)
	if settingsURL == "" && baseURL != "" {
		settingsURL = baseURL + "/settings"
	}
	if settingsURL == "" {
		settingsURL = "/settings"
	}

	groupViews := make([]emailGroupView, 0, len(groups))
	for _, g := range groups {
		extraLabel := ""
		if g.ExtraCount == 1 {
			extraLabel = "+ 1 video"
		} else if g.ExtraCount > 1 {
			extraLabel = fmt.Sprintf("+ %d videos", g.ExtraCount)
		}

		durText := formatDuration(g.Featured.DurationSeconds)
		pubTime := g.Featured.PublishedAt.In(loc).Format("3:04 PM")
		metaLine := pubTime
		if durText != "" {
			metaLine = durText + " • " + pubTime
		}

		groupViews = append(groupViews, emailGroupView{
			ChannelID:       g.ChannelID,
			ChannelTitle:    g.ChannelTitle,
			ChannelThumbURL: g.ChannelThumbURL,
			VideoID:         g.Featured.ID,
			VideoTitle:      g.Featured.Title,
			WatchURL:        "https://www.youtube.com/watch?v=" + g.Featured.ID,
			ThumbURL:        "https://i.ytimg.com/vi/" + g.Featured.ID + "/mqdefault.jpg",
			ExtraCount:      g.ExtraCount,
			ExtraLabel:      extraLabel,
			MetaLine:        metaLine,
		})
	}

	var rows []emailRowView
	for i := 0; i < len(groupViews); i += 2 {
		row := emailRowView{Cells: []emailGroupView{groupViews[i]}}
		if i+1 < len(groupViews) {
			row.Cells = append(row.Cells, groupViews[i+1])
		} else {
			row.Cells = append(row.Cells, emailGroupView{IsEmpty: true})
		}
		rows = append(rows, row)
	}

	discViews := make([]emailDiscoveryView, 0, len(data.Discovery))
	for i, rec := range data.Discovery {
		if i >= 3 {
			break
		}
		viewsText := formatViews(rec.ViewCount)
		durText := formatDuration(rec.DurationSeconds)
		var metaParts []string
		if viewsText != "" {
			metaParts = append(metaParts, viewsText)
		}
		if durText != "" {
			metaParts = append(metaParts, durText)
		}
		chTitle := strings.TrimSpace(rec.ChannelTitle)
		if chTitle == "" {
			chTitle = rec.ChannelID
		}
		discViews = append(discViews, emailDiscoveryView{
			VideoID:      rec.VideoID,
			VideoTitle:   rec.VideoTitle,
			WatchURL:     "https://www.youtube.com/watch?v=" + rec.VideoID,
			ThumbURL:     "https://i.ytimg.com/vi/" + rec.VideoID + "/mqdefault.jpg",
			ChannelTitle: chTitle,
			Reason:       rec.Reason,
			MetaLine:     strings.Join(metaParts, " • "),
		})
	}

	model := templateModel{
		Subject:        subject,
		RecipientName:  recipientName,
		DateLabel:      dateLabel,
		PreviewNotice:  strings.TrimSpace(data.PreviewNotice),
		HasUploads:     len(groupViews) > 0,
		Rows:           rows,
		Groups:         groupViews,
		Discovery:      discViews,
		HasDiscovery:   len(discViews) > 0,
		SettingsURL:    settingsURL,
		UnsubscribeURL: strings.TrimSpace(data.UnsubscribeURL),
	}

	var htmlBuf bytes.Buffer
	if err := digestHTMLTemplate.Execute(&htmlBuf, model); err != nil {
		return RenderedDigest{}, fmt.Errorf("render digest html: %w", err)
	}

	var textBuf bytes.Buffer
	if err := digestTextTemplate.Execute(&textBuf, model); err != nil {
		return RenderedDigest{}, fmt.Errorf("render digest text: %w", err)
	}

	return RenderedDigest{
		Subject:    subject,
		HTMLBody:   htmlBuf.String(),
		TextBody:   textBuf.String(),
		VideoCount: len(data.Videos),
		Groups:     groups,
	}, nil
}

func formatDuration(seconds int) string {
	if seconds <= 0 {
		return ""
	}
	h := seconds / 3600
	m := (seconds % 3600) / 60
	s := seconds % 60
	if h > 0 {
		return fmt.Sprintf("%d:%02d:%02d", h, m, s)
	}
	return fmt.Sprintf("%d:%02d", m, s)
}

func formatViews(views int64) string {
	if views <= 0 {
		return ""
	}
	return formatCompactCount(views) + " views"
}

func formatCompactCount(n int64) string {
	switch {
	case n >= 1_000_000_000:
		return fmt.Sprintf("%.1fB", float64(n)/1_000_000_000)
	case n >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(n)/1_000_000)
	case n >= 1_000:
		return fmt.Sprintf("%.1fK", float64(n)/1_000)
	default:
		return strconv.FormatInt(n, 10)
	}
}

const digestHTMLSource = `<!DOCTYPE html>
<html lang="en">
<head>
  <meta charset="UTF-8" />
  <meta name="viewport" content="width=device-width, initial-scale=1.0" />
  <title>{{.Subject}}</title>
</head>
<body style="margin:0; padding:0; background-color:#f0f0f0; font-family:Arial, Helvetica, sans-serif; color:#222222; font-size:13px; line-height:1.4;">
  <table role="presentation" width="100%" cellpadding="0" cellspacing="0" border="0" style="background-color:#f0f0f0;">
    <tr>
      <td align="center" style="padding:20px 10px;">
        <table role="presentation" width="600" cellpadding="0" cellspacing="0" border="0" style="width:600px; max-width:600px; background-color:#ffffff; border:1px solid #d4d4d4;">
          <tr>
            <td style="padding:14px 18px; border-bottom:1px solid #e2e2e2; background-color:#ffffff;">
              <table role="presentation" width="100%" cellpadding="0" cellspacing="0" border="0">
                <tr>
                  <td align="left" valign="middle">
                    <table role="presentation" cellpadding="0" cellspacing="0" border="0">
                      <tr>
                        <td valign="middle" style="padding-right:7px;">
                          <svg width="26" height="19" viewBox="0 0 36 26" aria-hidden="true" style="display:block;">
                            <defs>
                              <linearGradient id="vtDigestRed" x1="0" y1="0" x2="0" y2="1">
                                <stop offset="0%" stop-color="#e62d26" />
                                <stop offset="55%" stop-color="#cc181e" />
                                <stop offset="100%" stop-color="#a61015" />
                              </linearGradient>
                            </defs>
                            <path d="M35.2 4.1c-.4-1.6-1.7-2.8-3.3-3.2C29 0 18 0 18 0S7 0 4.1.9C2.5 1.3 1.2 2.5.8 4.1 0 7 0 13 0 13s0 6 .8 8.9c.4 1.6 1.7 2.8 3.3 3.2C7 26 18 26 18 26s11 0 13.9-.9c1.6-.4 2.9-1.6 3.3-3.2C36 19 36 13 36 13s0-6-.8-8.9z" fill="url(#vtDigestRed)" />
                            <polygon points="17.2,8.0 9.6,13 17.2,18.0" fill="#ffffff" />
                            <polygon points="26.0,8.0 18.4,13 26.0,18.0" fill="#ffffff" />
                          </svg>
                        </td>
                        <td valign="middle" style="font-family:Arial, Helvetica, sans-serif; font-size:19px; font-weight:bold; color:#222222; letter-spacing:-0.02em; line-height:1;">
                          <span style="letter-spacing:-0.025em;">V</span>ie<span style="letter-spacing:-0.03em;">w</span>Then
                        </td>
                      </tr>
                    </table>
                  </td>
                  <td align="right" valign="middle" style="font-family:Arial, Helvetica, sans-serif; font-size:12px; font-weight:bold; color:#666666;">
                    {{.DateLabel}}
                  </td>
                </tr>
              </table>
            </td>
          </tr>
          <tr>
            <td style="padding:14px 18px 8px 18px; font-family:Arial, Helvetica, sans-serif; font-size:13px; color:#333333;">
              {{.RecipientName}}, here are today's uploads from your subscriptions for <strong>{{.DateLabel}}</strong>.
              {{if .PreviewNotice}}
              <div style="margin-top:8px; padding:7px 10px; background-color:#f9f9f9; border:1px solid #e2e2e2; font-size:12px; color:#555555;">
                {{.PreviewNotice}}
              </div>
              {{end}}
            </td>
          </tr>
          <tr>
            <td style="padding:4px 8px 14px 8px;">
              {{if .HasUploads}}
              <table role="presentation" width="100%" cellpadding="0" cellspacing="0" border="0">
                {{range .Rows}}
                <tr>
                  {{range .Cells}}
                  {{if .IsEmpty}}
                  <td width="50%" valign="top" style="padding:10px;">&nbsp;</td>
                  {{else}}
                  <td width="50%" valign="top" style="padding:10px;">
                    <table role="presentation" width="100%" cellpadding="0" cellspacing="0" border="0">
                      <tr>
                        <td style="padding-bottom:6px;">
                          <table role="presentation" cellpadding="0" cellspacing="0" border="0" width="100%">
                            <tr>
                              {{if .ChannelThumbURL}}
                              <td width="22" valign="middle" style="padding-right:5px;">
                                <img src="{{.ChannelThumbURL}}" width="18" height="18" alt="" style="display:block; border:0; border-radius:0;" />
                              </td>
                              {{end}}
                              <td valign="middle" style="font-family:Arial, Helvetica, sans-serif; font-size:12px; font-weight:bold; color:#333333;">
                                {{.ChannelTitle}}
                                {{if gt .ExtraCount 0}}
                                <span style="display:inline-block; margin-left:4px; padding:1px 5px; background-color:#eeeeee; color:#444444; font-size:10px; font-weight:bold; border:1px solid #d8d8d8;">+ {{.ExtraCount}} video{{if gt .ExtraCount 1}}s{{end}}</span>
                                {{end}}
                              </td>
                            </tr>
                          </table>
                        </td>
                      </tr>
                      <tr>
                        <td style="padding-bottom:6px;">
                          <a href="{{.WatchURL}}" target="_blank" rel="noopener" style="text-decoration:none; border:0;">
                            <img src="{{.ThumbURL}}" width="260" alt="{{.VideoTitle}}" style="display:block; width:100%; max-width:260px; height:auto; border:0; border-radius:0;" />
                          </a>
                        </td>
                      </tr>
                      <tr>
                        <td style="font-family:Arial, Helvetica, sans-serif; font-size:13px; font-weight:bold; line-height:1.3; padding-bottom:3px;">
                          <a href="{{.WatchURL}}" target="_blank" rel="noopener" style="color:#167ac6; text-decoration:none;">{{.VideoTitle}}</a>
                        </td>
                      </tr>
                      <tr>
                        <td style="font-family:Arial, Helvetica, sans-serif; font-size:11px; color:#666666;">
                          {{.MetaLine}}
                        </td>
                      </tr>
                    </table>
                  </td>
                  {{end}}
                  {{end}}
                </tr>
                {{end}}
              </table>
              {{else}}
              <div style="padding:14px 10px; font-family:Arial, Helvetica, sans-serif; font-size:12px; color:#666666;">
                No uploads were recorded from your subscriptions for this projected window yet.
              </div>
              {{end}}
            </td>
          </tr>
          {{if .HasDiscovery}}
          <tr>
            <td style="padding:14px 10px 16px 10px; background-color:#f9f9f9; border-top:1px solid #e2e2e2;">
              <div style="padding:0 8px 8px 8px; font-family:Arial, Helvetica, sans-serif; font-size:13px; font-weight:bold; color:#333333;">
                Also uploaded on {{.DateLabel}}...
              </div>
              <table role="presentation" width="100%" cellpadding="0" cellspacing="0" border="0">
                <tr>
                  {{range .Discovery}}
                  <td width="33%" valign="top" style="padding:6px 8px;">
                    <table role="presentation" width="100%" cellpadding="0" cellspacing="0" border="0">
                      <tr>
                        <td style="padding-bottom:5px;">
                          <a href="{{.WatchURL}}" target="_blank" rel="noopener" style="text-decoration:none; border:0;">
                            <img src="{{.ThumbURL}}" width="172" alt="{{.VideoTitle}}" style="display:block; width:100%; max-width:172px; height:auto; border:0; border-radius:0;" />
                          </a>
                        </td>
                      </tr>
                      <tr>
                        <td style="font-family:Arial, Helvetica, sans-serif; font-size:12px; font-weight:bold; line-height:1.25; padding-bottom:3px;">
                          <a href="{{.WatchURL}}" target="_blank" rel="noopener" style="color:#167ac6; text-decoration:none;">{{.VideoTitle}}</a>
                        </td>
                      </tr>
                      <tr>
                        <td style="font-family:Arial, Helvetica, sans-serif; font-size:11px; color:#555555;">
                          {{.ChannelTitle}}
                        </td>
                      </tr>
                      <tr>
                        <td style="font-family:Arial, Helvetica, sans-serif; font-size:10px; color:#777777; padding-top:2px;">
                          {{if .Reason}}{{.Reason}}{{end}}{{if and .Reason .MetaLine}} • {{end}}{{if .MetaLine}}{{.MetaLine}}{{end}}
                        </td>
                      </tr>
                    </table>
                  </td>
                  {{end}}
                </tr>
              </table>
            </td>
          </tr>
          {{end}}
          <tr>
            <td style="padding:12px 18px; background-color:#f4f4f4; border-top:1px solid #e2e2e2; font-family:Arial, Helvetica, sans-serif; font-size:11px; color:#666666; line-height:1.5;">
              <div>
                <a href="{{.SettingsURL}}" style="color:#167ac6; text-decoration:none;">Manage preferences</a>
                {{if .UnsubscribeURL}} &middot; <a href="{{.UnsubscribeURL}}" style="color:#167ac6; text-decoration:none;">Unsubscribe</a>{{end}}
              </div>
              <div style="margin-top:4px; color:#777777;">
                Not affiliated with YouTube. &middot; <a href="https://www.youtube.com/t/terms" style="color:#666666; text-decoration:underline;">YouTube Terms</a> &middot; ViewThen (AGPLv3)
              </div>
            </td>
          </tr>
        </table>
      </td>
    </tr>
  </table>
</body>
</html>
`

const digestTextSource = `ViewThen Daily Digest — {{.DateLabel}}

{{.RecipientName}}, here are today's uploads from your subscriptions for {{.DateLabel}}.
{{if .PreviewNotice}}
Note: {{.PreviewNotice}}
{{end}}
{{if .HasUploads}}
{{range .Groups}}- {{.ChannelTitle}}{{if .ExtraLabel}} ({{.ExtraLabel}}){{end}}: {{.VideoTitle}} — {{.WatchURL}} [{{.MetaLine}}]
{{end}}{{else}}No uploads were recorded from your subscriptions for this projected window yet.
{{end}}{{if .HasDiscovery}}
Also uploaded on {{.DateLabel}}...
{{range .Discovery}}- {{.ChannelTitle}}: {{.VideoTitle}} — {{.WatchURL}}{{if .Reason}} ({{.Reason}}{{if .MetaLine}} • {{.MetaLine}}{{end}}){{else if .MetaLine}} ({{.MetaLine}}){{end}}
{{end}}{{end}}
Manage preferences: {{.SettingsURL}}
{{if .UnsubscribeURL}}Unsubscribe: {{.UnsubscribeURL}}
{{end}}Not affiliated with YouTube. YouTube Terms: https://www.youtube.com/t/terms | ViewThen (AGPLv3)
`
