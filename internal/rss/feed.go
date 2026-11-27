// Package rss generates private RFC 4287 Atom 1.0 feeds for ViewThen users.
package rss

import (
	"encoding/xml"
	"fmt"
	"html"
	"net/url"
	"strings"
	"time"

	"github.com/chitudorin/viewthen/internal/store"
	"github.com/chitudorin/viewthen/internal/timeproj"
)

const atomNamespace = "http://www.w3.org/2005/Atom"

// Feed represents an RFC 4287 Atom 1.0 document.
type Feed struct {
	XMLName xml.Name `xml:"http://www.w3.org/2005/Atom feed"`
	ID      string   `xml:"id"`
	Title   string   `xml:"title"`
	Updated string   `xml:"updated"`
	Links   []Link   `xml:"link"`
	Entries []Entry  `xml:"entry"`
}

// Link represents an Atom <link> element.
type Link struct {
	Href string `xml:"href,attr"`
	Rel  string `xml:"rel,attr,omitempty"`
	Type string `xml:"type,attr,omitempty"`
}

// Author represents an Atom <author> element.
type Author struct {
	Name string `xml:"name"`
	URI  string `xml:"uri,omitempty"`
}

// Content represents an Atom <content> element.
type Content struct {
	Type string `xml:"type,attr"`
	Body string `xml:",chardata"`
}

// Entry represents an Atom <entry> element.
type Entry struct {
	ID        string  `xml:"id"`
	Title     string  `xml:"title"`
	Link      Link    `xml:"link"`
	Published string  `xml:"published"`
	Updated   string  `xml:"updated"`
	Author    Author  `xml:"author"`
	Content   Content `xml:"content"`
}

// FeedParams supplies inputs for deterministic Atom 1.0 feed generation.
type FeedParams struct {
	User     store.User
	Year     int
	Location *time.Location
	Now      time.Time
	BaseURL  string
	Videos   []store.FeedVideo
}

// BuildAtomFeed renders a deterministic RFC 4287 Atom 1.0 XML document.
func BuildAtomFeed(p FeedParams) ([]byte, error) {
	loc := p.Location
	if loc == nil {
		loc = time.UTC
	}
	sched := p.User.ReplaySchedule()
	if sched.StartDate == nil && p.Year != 0 {
		sched.TargetYear = p.Year
	}
	projected := timeproj.ProjectSchedule(p.Now, loc, sched)
	year := projected.Year

	base := strings.TrimRight(strings.TrimSpace(p.BaseURL), "/")
	selfHref := base + "/rss/" + url.PathEscape(p.User.RSSToken) + ".xml"
	altHref := base + "/subscriptions"

	updatedAt := projected.StartUTC.UTC()
	if len(p.Videos) > 0 {
		latest := p.Videos[0].PublishedAt.UTC()
		for _, v := range p.Videos[1:] {
			if pub := v.PublishedAt.UTC(); pub.After(latest) {
				latest = pub
			}
		}
		updatedAt = latest
	}

	entries := make([]Entry, 0, len(p.Videos))
	for _, v := range p.Videos {
		watchURL := youtubeWatchURL(v.ID)
		pubUTC := v.PublishedAt.UTC()
		pubRFC3339 := pubUTC.Format(time.RFC3339)

		chTitle := v.ChannelTitle
		if chTitle == "" {
			chTitle = v.ChannelID
		}
		var chURI string
		if v.ChannelID != "" {
			chURI = "https://www.youtube.com/channel/" + url.PathEscape(v.ChannelID)
		}

		entries = append(entries, Entry{
			ID:    watchURL,
			Title: v.Title,
			Link: Link{
				Href: watchURL,
				Rel:  "alternate",
				Type: "text/html",
			},
			Published: pubRFC3339,
			Updated:   pubRFC3339,
			Author: Author{
				Name: chTitle,
				URI:  chURI,
			},
			Content: Content{
				Type: "html",
				Body: buildEntryHTML(v, chTitle, watchURL, loc),
			},
		})
	}

	doc := Feed{
		XMLName: xml.Name{Space: atomNamespace, Local: "feed"},
		ID:      fmt.Sprintf("tag:viewthen.com,2026:feed:%d:%d", p.User.ID, year),
		Title:   fmt.Sprintf("ViewThen \u2014 %d Subscriptions", year),
		Updated: updatedAt.Format(time.RFC3339),
		Links: []Link{
			{Href: selfHref, Rel: "self", Type: "application/atom+xml"},
			{Href: altHref, Rel: "alternate", Type: "text/html"},
		},
		Entries: entries,
	}

	body, err := xml.MarshalIndent(doc, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("marshal atom feed: %w", err)
	}

	out := make([]byte, 0, len(xml.Header)+len(body)+1)
	out = append(out, xml.Header...)
	out = append(out, body...)
	out = append(out, '\n')
	return out, nil
}

func buildEntryHTML(v store.FeedVideo, channelTitle, watchURL string, loc *time.Location) string {
	escapedURL := html.EscapeString(watchURL)
	escapedTitle := html.EscapeString(v.Title)
	escapedChannel := html.EscapeString(channelTitle)
	thumbURL := html.EscapeString("https://i.ytimg.com/vi/" + url.PathEscape(v.ID) + "/mqdefault.jpg")
	dateLabel := html.EscapeString(v.PublishedAt.In(loc).Format("Jan 2, 2006"))

	var b strings.Builder
	b.WriteString(`<p><a href="`)
	b.WriteString(escapedURL)
	b.WriteString(`"><img src="`)
	b.WriteString(thumbURL)
	b.WriteString(`" width="320" height="180" alt="`)
	b.WriteString(escapedTitle)
	b.WriteString(`" /></a></p>`)
	b.WriteString(`<p><a href="`)
	b.WriteString(escapedURL)
	b.WriteString(`">`)
	b.WriteString(escapedTitle)
	b.WriteString(`</a> &mdash; `)
	b.WriteString(escapedChannel)
	if dur := formatDuration(v.DurationSeconds); dur != "" {
		b.WriteString(` (`)
		b.WriteString(html.EscapeString(dur))
		b.WriteString(`)`)
	}
	b.WriteString(` &middot; `)
	b.WriteString(dateLabel)
	b.WriteString(`</p>`)
	return b.String()
}

func youtubeWatchURL(videoID string) string {
	return "https://www.youtube.com/watch?v=" + url.QueryEscape(videoID)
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
