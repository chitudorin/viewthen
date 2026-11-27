// Package timeproj projects real-world calendar dates onto past YouTube era years
// (2009 through currentYear-1) and computes rolling 7-day feed windows and chronological day buckets.
package timeproj

import (
	"strings"
	"time"
)

const (
	// MinYear is the earliest supported ViewThen target year.
	MinYear = 2009
	// DefaultYear is the default target year for new users and zero-value fallbacks.
	DefaultYear = 2013
)

// ProjectedDate holds a real-world calendar date projected into a target era year.
type ProjectedDate struct {
	Year          int
	Month         time.Month
	Day           int
	DateLabel     string
	MonthDayLabel string
	StartUTC      time.Time
	EndUTC        time.Time
	LocalDate     time.Time
}

// Bucket represents a chronological group heading in the 7-day web feed.
type Bucket struct {
	Key   string
	Label string
}

// ReplaySchedule holds either a target year following the real-world month/day
// or a custom start date anchored to the real-world calendar date when set.
type ReplaySchedule struct {
	TargetYear int
	StartDate  *time.Time
	AnchorDate *time.Time
}

// DaysInMonth returns the number of calendar days in month for year.
func DaysInMonth(year int, month time.Month) int {
	if month < time.January || month > time.December {
		return 0
	}
	return time.Date(year, month+1, 0, 0, 0, 0, 0, time.UTC).Day()
}

// MaxYearFor returns the latest supported target year for now (now.UTC().Year() - 1,
// floored at MinYear).
func MaxYearFor(now time.Time) int {
	if now.IsZero() {
		now = time.Now()
	}
	max := now.UTC().Year() - 1
	if max < MinYear {
		return MinYear
	}
	return max
}

// MaxYear returns the latest supported target year for the current wall clock.
func MaxYear() int {
	return MaxYearFor(time.Now())
}

// SupportedYears returns all supported replay years from MinYear through MaxYearFor(now).
func SupportedYears(now time.Time) []int {
	maxYear := MaxYearFor(now)
	years := make([]int, 0, maxYear-MinYear+1)
	for y := MinYear; y <= maxYear; y++ {
		years = append(years, y)
	}
	return years
}

// ValidYearAt reports whether year is within [MinYear, MaxYearFor(now)].
func ValidYearAt(year int, now time.Time) bool {
	return year >= MinYear && year <= MaxYearFor(now)
}

// ValidYear reports whether year is within [MinYear, MaxYear()].
func ValidYear(year int) bool {
	return ValidYearAt(year, time.Now())
}

// ClampYearAt clamps year into [MinYear, MaxYearFor(now)].
func ClampYearAt(year int, now time.Time) int {
	if year < MinYear {
		return MinYear
	}
	maxYear := MaxYearFor(now)
	if year > maxYear {
		return maxYear
	}
	return year
}

// ClampYear clamps year into [MinYear, MaxYear()].
func ClampYear(year int) int {
	return ClampYearAt(year, time.Now())
}

// ParseLocation parses an IANA timezone name, falling back to time.UTC if empty or invalid.
func ParseLocation(tz string) *time.Location {
	trimmed := strings.TrimSpace(tz)
	if trimmed == "" {
		return time.UTC
	}
	loc, err := time.LoadLocation(trimmed)
	if err != nil || loc == nil {
		return time.UTC
	}
	return loc
}

// ProjectDate projects the calendar month and day of now in loc onto targetYear.
// If targetYear is 0, DefaultYear is used; otherwise targetYear is clamped to [MinYear, MaxYear].
// February 29 maps to February 28 when targetYear is not a leap year.
func ProjectDate(now time.Time, loc *time.Location, targetYear int) ProjectedDate {
	if loc == nil {
		loc = time.UTC
	}
	if now.IsZero() {
		now = time.Now()
	}
	if targetYear == 0 {
		targetYear = DefaultYear
	} else {
		targetYear = ClampYearAt(targetYear, now)
	}

	localNow := now.In(loc)
	month := localNow.Month()
	day := localNow.Day()
	if month == time.February && day == 29 && !isLeapYear(targetYear) {
		day = 28
	}

	return newProjectedDate(targetYear, month, day, loc)
}

// ProjectSchedule projects now onto either a custom anchored replay schedule or,
// when sched.StartDate or sched.AnchorDate is nil, today's month/day in sched.TargetYear.
func ProjectSchedule(now time.Time, loc *time.Location, sched ReplaySchedule) ProjectedDate {
	if loc == nil {
		loc = time.UTC
	}
	if now.IsZero() {
		now = time.Now()
	}
	if sched.StartDate == nil || sched.AnchorDate == nil {
		return ProjectDate(now, loc, sched.TargetYear)
	}

	localNow := now.In(loc)
	realDay := time.Date(localNow.Year(), localNow.Month(), localNow.Day(), 0, 0, 0, 0, time.UTC)
	anchorDay := time.Date(sched.AnchorDate.Year(), sched.AnchorDate.Month(), sched.AnchorDate.Day(), 0, 0, 0, 0, time.UTC)
	elapsedDays := int(realDay.Sub(anchorDay) / (24 * time.Hour))

	startDay := time.Date(sched.StartDate.Year(), sched.StartDate.Month(), sched.StartDate.Day(), 0, 0, 0, 0, time.UTC)
	projectedDay := startDay.AddDate(0, 0, elapsedDays)

	minDate := time.Date(MinYear, time.January, 1, 0, 0, 0, 0, time.UTC)
	maxDate := time.Date(MaxYearFor(now), time.December, 31, 0, 0, 0, 0, time.UTC)
	if projectedDay.Before(minDate) {
		projectedDay = minDate
	} else if projectedDay.After(maxDate) {
		projectedDay = maxDate
	}

	return newProjectedDate(projectedDay.Year(), projectedDay.Month(), projectedDay.Day(), loc)
}

func newProjectedDate(year int, month time.Month, day int, loc *time.Location) ProjectedDate {
	localStart := time.Date(year, month, day, 0, 0, 0, 0, loc)
	localEnd := time.Date(year, month, day, 23, 59, 59, 999999999, loc)

	return ProjectedDate{
		Year:          year,
		Month:         month,
		Day:           day,
		DateLabel:     localStart.Format("Jan 2, 2006"),
		MonthDayLabel: localStart.Format("Jan 2"),
		StartUTC:      localStart.UTC(),
		EndUTC:        localEnd.UTC(),
		LocalDate:     localStart,
	}
}

// FeedWindowForDate returns the 7-day rolling UTC window ending on today.
func FeedWindowForDate(today ProjectedDate) (startUTC, endUTC time.Time) {
	startLocal := today.LocalDate.AddDate(0, 0, -6)
	return startLocal.UTC(), today.EndUTC
}

// FeedWindow returns the 7-day rolling UTC window ending on projectedToday:
// from (projectedToday - 6 days) 00:00:00 in loc through projectedToday 23:59:59.999999999 in loc.
func FeedWindow(now time.Time, loc *time.Location, targetYear int) (startUTC, endUTC time.Time) {
	return FeedWindowForDate(ProjectDate(now, loc, targetYear))
}

// BucketForProjectedDate classifies videoPubAt into "today", "yesterday", or "earlier"
// relative to today in loc.
func BucketForProjectedDate(videoPubAt time.Time, today ProjectedDate, loc *time.Location) Bucket {
	if loc == nil {
		loc = time.UTC
	}
	yesterday := today.LocalDate.AddDate(0, 0, -1)

	vidLocal := videoPubAt.In(loc)
	vy, vm, vd := vidLocal.Date()

	if vy == today.LocalDate.Year() && vm == today.LocalDate.Month() && vd == today.LocalDate.Day() {
		return Bucket{
			Key:   "today",
			Label: "Today \u2014 " + today.DateLabel,
		}
	}
	if vy == yesterday.Year() && vm == yesterday.Month() && vd == yesterday.Day() {
		return Bucket{
			Key:   "yesterday",
			Label: "Yesterday \u2014 " + yesterday.Format("Jan 2, 2006"),
		}
	}
	return Bucket{
		Key:   "earlier",
		Label: "Earlier this week",
	}
}

// BucketForTime classifies videoPubAt into "today", "yesterday", or "earlier"
// relative to the projected date of now in loc and targetYear.
func BucketForTime(videoPubAt, now time.Time, loc *time.Location, targetYear int) Bucket {
	if loc == nil {
		loc = time.UTC
	}
	return BucketForProjectedDate(videoPubAt, ProjectDate(now, loc, targetYear), loc)
}

func isLeapYear(year int) bool {
	return (year%4 == 0 && year%100 != 0) || year%400 == 0
}
