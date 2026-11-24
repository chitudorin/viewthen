// Package takeout parses and validates Google Takeout YouTube subscriptions.csv exports.
package takeout

import (
	"bytes"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
)

const (
	// MaxInputBytes is the maximum CSV byte size accepted (2 MiB).
	MaxInputBytes = 2 << 20
	// MaxRows is the maximum number of data rows accepted per CSV import.
	MaxRows = 5000
)

var (
	// ErrInputTooLarge is returned when the CSV payload exceeds MaxInputBytes.
	ErrInputTooLarge = errors.New("takeout: CSV input exceeds 2 MiB limit")
	// ErrTooManyRows is returned when the CSV contains more than MaxRows data rows.
	ErrTooManyRows = errors.New("takeout: CSV exceeds 5,000 row limit")
)

var (
	channelIDPattern  = regexp.MustCompile(`^UC[A-Za-z0-9_-]{22}$`)
	channelURLPattern = regexp.MustCompile(`/channel/(UC[A-Za-z0-9_-]{22})(?:[/?#&]|$)`)
)

// Channel represents a parsed YouTube subscription entry from a Takeout CSV.
type Channel struct {
	ID    string `json:"channel_id"`
	Title string `json:"title"`
}

// ParseResult holds parsed deduplicated channels and row accounting metrics.
type ParseResult struct {
	Channels      []Channel `json:"channels"`
	TotalRows     int       `json:"total_rows"`
	InvalidRows   int       `json:"invalid_rows"`
	DuplicateRows int       `json:"duplicate_rows"`
}

// IsValidChannelID reports whether id matches YouTube's UC channel ID format.
func IsValidChannelID(id string) bool {
	return channelIDPattern.MatchString(strings.TrimSpace(id))
}

// ExtractChannelID extracts and validates a UC... channel ID from either a bare
// channel ID or a YouTube channel URL containing /channel/UC....
func ExtractChannelID(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", false
	}
	if channelIDPattern.MatchString(trimmed) {
		return trimmed, true
	}
	if idx := strings.Index(trimmed, "/channel/"); idx >= 0 {
		if m := channelURLPattern.FindStringSubmatch(trimmed[idx:]); len(m) == 2 {
			return m[1], true
		}
	}
	return "", false
}

// ParseSubscriptionsCSV parses a Google Takeout subscriptions.csv stream.
// It handles UTF-8 BOM, CRLF/LF line endings, quoted commas/quotes, header detection,
// /channel/UC... URL fallback, positional fallback, UC ID validation, order-preserving
// deduplication, and 2 MiB / 5,000-row limits.
func ParseSubscriptionsCSV(r io.Reader) (ParseResult, error) {
	if r == nil {
		return ParseResult{Channels: []Channel{}}, nil
	}

	raw, err := io.ReadAll(io.LimitReader(r, MaxInputBytes+1))
	if err != nil {
		return ParseResult{}, fmt.Errorf("takeout: read csv: %w", err)
	}
	if len(raw) > MaxInputBytes {
		return ParseResult{}, ErrInputTooLarge
	}

	// Strip UTF-8 BOM if present.
	raw = bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF})
	if len(bytes.TrimSpace(raw)) == 0 {
		return ParseResult{Channels: []Channel{}}, nil
	}

	cr := csv.NewReader(bytes.NewReader(raw))
	cr.FieldsPerRecord = -1
	cr.TrimLeadingSpace = false

	result := ParseResult{
		Channels: []Channel{},
	}
	seen := make(map[string]int)

	cols := headerIndices{id: -1, url: -1, title: -1}
	headerChecked := false

	for {
		record, err := cr.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return ParseResult{}, fmt.Errorf("takeout: parse csv: %w", err)
		}
		if isBlankRecord(record) {
			continue
		}

		if !headerChecked {
			headerChecked = true
			if detected, ok := detectHeader(record); ok {
				cols = detected
				continue
			}
		}

		result.TotalRows++
		if result.TotalRows > MaxRows {
			return ParseResult{}, ErrTooManyRows
		}

		id, title, ok := extractRow(record, cols)
		if !ok {
			result.InvalidRows++
			continue
		}

		if idx, exists := seen[id]; exists {
			result.DuplicateRows++
			if result.Channels[idx].Title == "" && title != "" {
				result.Channels[idx].Title = title
			}
			continue
		}

		seen[id] = len(result.Channels)
		result.Channels = append(result.Channels, Channel{
			ID:    id,
			Title: title,
		})
	}

	return result, nil
}

type headerIndices struct {
	id       int
	url      int
	title    int
	hasKnown bool
}

func detectHeader(record []string) (headerIndices, bool) {
	idx := headerIndices{id: -1, url: -1, title: -1}
	for i, cell := range record {
		norm := normalizeHeader(cell)
		switch norm {
		case "channel id", "channel_id", "id":
			if idx.id == -1 {
				idx.id = i
			}
		case "channel url", "channel_url", "url":
			if idx.url == -1 {
				idx.url = i
			}
		case "channel title", "channel_title", "title", "name":
			if idx.title == -1 {
				idx.title = i
			}
		}
	}
	if idx.id >= 0 || idx.url >= 0 {
		idx.hasKnown = true
		return idx, true
	}
	return idx, false
}

func normalizeHeader(s string) string {
	s = strings.TrimPrefix(s, "\ufeff")
	s = strings.ToLower(strings.TrimSpace(s))
	return strings.Join(strings.Fields(s), " ")
}

func extractRow(record []string, cols headerIndices) (string, string, bool) {
	if cols.hasKnown {
		var id string
		var ok bool
		if cols.id >= 0 && cols.id < len(record) {
			id, ok = ExtractChannelID(record[cols.id])
		}
		if !ok && cols.url >= 0 && cols.url < len(record) {
			id, ok = ExtractChannelID(record[cols.url])
		}
		if !ok {
			return "", "", false
		}

		var title string
		if cols.title >= 0 && cols.title < len(record) {
			title = strings.TrimSpace(record[cols.title])
		}
		return id, title, true
	}

	// Positional fallback when no header row is present.
	idCol := -1
	var id string
	for i := 0; i < len(record) && i < 2; i++ {
		if extracted, ok := ExtractChannelID(record[i]); ok {
			id = extracted
			idCol = i
			break
		}
	}
	if idCol == -1 {
		return "", "", false
	}

	var title string
	switch {
	case len(record) >= 3:
		title = strings.TrimSpace(record[2])
	case len(record) == 2:
		otherCol := 1 - idCol
		candidate := strings.TrimSpace(record[otherCol])
		if _, isURLOrID := ExtractChannelID(candidate); !isURLOrID && !strings.HasPrefix(strings.ToLower(candidate), "http") {
			title = candidate
		}
	}

	return id, title, true
}

func isBlankRecord(record []string) bool {
	for _, cell := range record {
		if strings.TrimSpace(cell) != "" {
			return false
		}
	}
	return true
}
