// Package youtube implements an official YouTube Data API v3 client for ViewThen.
package youtube

import (
	"fmt"
	"strconv"
	"strings"
)

// ParseISO8601Duration parses an ISO 8601 duration string (such as "PT4M13S",
// "PT1H2M3S", "P1DT2H", or "P0D") and returns the total duration in seconds.
func ParseISO8601Duration(raw string) (int, error) {
	s := strings.TrimSpace(raw)
	if len(s) < 2 || s[0] != 'P' {
		return 0, fmt.Errorf("invalid ISO 8601 duration %q", raw)
	}
	s = s[1:]

	datePart, timePart, hasTime := strings.Cut(s, "T")
	if datePart == "" && !hasTime {
		return 0, fmt.Errorf("invalid ISO 8601 duration %q", raw)
	}
	if hasTime && timePart == "" {
		return 0, fmt.Errorf("invalid ISO 8601 duration %q", raw)
	}

	var total int64

	if datePart != "" {
		days, err := parseDurationSection(datePart, map[byte]int64{
			'W': 7 * 86400,
			'D': 86400,
		})
		if err != nil {
			return 0, fmt.Errorf("invalid ISO 8601 duration %q: %w", raw, err)
		}
		total += days
	}

	if hasTime {
		secs, err := parseDurationSection(timePart, map[byte]int64{
			'H': 3600,
			'M': 60,
			'S': 1,
		})
		if err != nil {
			return 0, fmt.Errorf("invalid ISO 8601 duration %q: %w", raw, err)
		}
		total += secs
	}

	return int(total), nil
}

func parseDurationSection(section string, multipliers map[byte]int64) (int64, error) {
	var total int64
	i := 0
	for i < len(section) {
		numStart := i
		for i < len(section) && section[i] >= '0' && section[i] <= '9' {
			i++
		}
		if i == numStart || i >= len(section) {
			return 0, fmt.Errorf("unexpected token in %q", section)
		}
		val, err := strconv.ParseInt(section[numStart:i], 10, 64)
		if err != nil || val < 0 {
			return 0, fmt.Errorf("invalid number in %q", section)
		}
		unit := section[i]
		mult, ok := multipliers[unit]
		if !ok {
			return 0, fmt.Errorf("unsupported unit %q in %q", unit, section)
		}
		total += val * mult
		i++
	}
	return total, nil
}

// FormatDuration formats a non-negative duration in seconds as "M:SS" or "H:MM:SS".
func FormatDuration(seconds int) string {
	if seconds < 0 {
		seconds = 0
	}
	h := seconds / 3600
	m := (seconds % 3600) / 60
	s := seconds % 60
	if h > 0 {
		return fmt.Sprintf("%d:%02d:%02d", h, m, s)
	}
	return fmt.Sprintf("%d:%02d", m, s)
}
