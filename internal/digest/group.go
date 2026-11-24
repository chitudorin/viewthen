// Package digest implements ViewThen's daily retro email digest grouping,
// RFC 8058 unsubscribe tokens, 2013 HTML/text rendering, mailers, and HTTP/CLI runners.
package digest

import (
	"fmt"
	"sort"
	"strings"

	"github.com/chitudorin/viewthen/internal/store"
)

// ChannelGroup aggregates a single channel's uploads for the daily email digest.
type ChannelGroup struct {
	ChannelID       string
	ChannelTitle    string
	ChannelThumbURL string
	Featured        store.FeedVideo
	ExtraCount      int
	TotalCount      int
}

// GroupByChannel groups uploads by ChannelID for email digest rendering, picking each
// channel's latest upload (PublishedAt DESC, tie-broken by ID ASC) as Featured.
// Resulting groups are ordered by Featured.PublishedAt DESC, tie-broken by ChannelID ASC.
func GroupByChannel(videos []store.FeedVideo) []ChannelGroup {
	if len(videos) == 0 {
		return nil
	}

	byChannel := make(map[string]*ChannelGroup)
	for _, v := range videos {
		existing, ok := byChannel[v.ChannelID]
		if !ok {
			title := strings.TrimSpace(v.ChannelTitle)
			if title == "" {
				title = v.ChannelID
			}
			byChannel[v.ChannelID] = &ChannelGroup{
				ChannelID:       v.ChannelID,
				ChannelTitle:    title,
				ChannelThumbURL: strings.TrimSpace(v.ChannelThumbnailURL),
				Featured:        v,
				TotalCount:      1,
			}
			continue
		}

		existing.TotalCount++
		if isNewerFeatured(v, existing.Featured) {
			existing.Featured = v
			if title := strings.TrimSpace(v.ChannelTitle); title != "" {
				existing.ChannelTitle = title
			}
			if thumb := strings.TrimSpace(v.ChannelThumbnailURL); thumb != "" {
				existing.ChannelThumbURL = thumb
			}
		}
	}

	groups := make([]ChannelGroup, 0, len(byChannel))
	for _, g := range byChannel {
		g.ExtraCount = g.TotalCount - 1
		groups = append(groups, *g)
	}

	sort.Slice(groups, func(i, j int) bool {
		if !groups[i].Featured.PublishedAt.Equal(groups[j].Featured.PublishedAt) {
			return groups[i].Featured.PublishedAt.After(groups[j].Featured.PublishedAt)
		}
		return groups[i].ChannelID < groups[j].ChannelID
	})

	return groups
}

func isNewerFeatured(candidate, current store.FeedVideo) bool {
	if !candidate.PublishedAt.Equal(current.PublishedAt) {
		return candidate.PublishedAt.After(current.PublishedAt)
	}
	return candidate.ID < current.ID
}

// BuildSubject creates a sanitized email subject from the grouped digest uploads.
func BuildSubject(groups []ChannelGroup, totalVideos int) string {
	if len(groups) == 0 {
		return "Your ViewThen daily digest"
	}

	chTitle := sanitizeHeaderValue(groups[0].ChannelTitle)
	if chTitle == "" {
		chTitle = sanitizeHeaderValue(groups[0].ChannelID)
	}
	videoTitle := sanitizeHeaderValue(groups[0].Featured.Title)

	if totalVideos <= 1 && groups[0].TotalCount <= 1 {
		return sanitizeHeaderValue(fmt.Sprintf("%s: %q", chTitle, videoTitle))
	}
	return sanitizeHeaderValue(fmt.Sprintf("%s: %q and more videos", chTitle, videoTitle))
}

func sanitizeHeaderValue(s string) string {
	replacer := strings.NewReplacer("\r", " ", "\n", " ", "\x00", "")
	cleaned := replacer.Replace(s)
	return strings.TrimSpace(cleaned)
}
