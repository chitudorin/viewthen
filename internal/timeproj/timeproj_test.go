package timeproj

import (
	"testing"
	"time"
)

func TestYearValidationAndClamp(t *testing.T) {
	if MinYear != 2009 || DefaultYear != 2013 {
		t.Fatalf("unexpected year constants: Min=%d Default=%d", MinYear, DefaultYear)
	}

	now2026 := time.Date(2026, time.November, 25, 8, 0, 0, 0, time.UTC)
	if got := MaxYearFor(now2026); got != 2025 {
		t.Fatalf("MaxYearFor(2026) = %d, want 2025", got)
	}
	now2027 := time.Date(2027, time.January, 1, 0, 0, 0, 0, time.UTC)
	if got := MaxYearFor(now2027); got != 2026 {
		t.Fatalf("MaxYearFor(2027) = %d, want 2026", got)
	}

	years := SupportedYears(now2026)
	if len(years) != 17 || years[0] != 2009 || years[len(years)-1] != 2025 {
		t.Fatalf("SupportedYears(2026) = %v, want 2009..2025", years)
	}

	for y := 2009; y <= 2025; y++ {
		if !ValidYearAt(y, now2026) {
			t.Errorf("ValidYearAt(%d, 2026) = false, want true", y)
		}
		if ClampYearAt(y, now2026) != y {
			t.Errorf("ClampYearAt(%d, 2026) = %d, want %d", y, ClampYearAt(y, now2026), y)
		}
	}

	if ValidYearAt(2008, now2026) || ValidYearAt(2026, now2026) || ValidYearAt(0, now2026) {
		t.Fatal("ValidYearAt accepted out-of-range year")
	}
	if ClampYearAt(2005, now2026) != 2009 {
		t.Fatalf("ClampYearAt(2005) = %d, want 2009", ClampYearAt(2005, now2026))
	}
	if ClampYearAt(2030, now2026) != 2025 {
		t.Fatalf("ClampYearAt(2030) = %d, want 2025", ClampYearAt(2030, now2026))
	}
	if MaxYear() < 2016 || !ValidYear(2024) {
		t.Fatalf("expected runtime MaxYear >= 2016 and ValidYear(2024)=true")
	}
}

func TestParseLocation(t *testing.T) {
	if loc := ParseLocation(""); loc != time.UTC {
		t.Fatalf("ParseLocation(\"\") = %v, want UTC", loc)
	}
	if loc := ParseLocation("Invalid/Zone"); loc != time.UTC {
		t.Fatalf("ParseLocation(invalid) = %v, want UTC", loc)
	}
	ny := ParseLocation("America/New_York")
	if ny.String() != "America/New_York" {
		t.Fatalf("ParseLocation(America/New_York) = %v", ny)
	}
}

func TestProjectDateLeapAndNonLeapFeb29(t *testing.T) {
	// Feb 29, 2024 UTC.
	leapNow := time.Date(2024, time.February, 29, 15, 30, 0, 0, time.UTC)

	// Non-leap target year (2013) maps Feb 29 -> Feb 28.
	proj2013 := ProjectDate(leapNow, time.UTC, 2013)
	if proj2013.Year != 2013 || proj2013.Month != time.February || proj2013.Day != 28 {
		t.Fatalf("2013 projection = %+v, want 2013-02-28", proj2013)
	}
	if proj2013.DateLabel != "Feb 28, 2013" || proj2013.MonthDayLabel != "Feb 28" {
		t.Fatalf("2013 labels = (%q, %q)", proj2013.DateLabel, proj2013.MonthDayLabel)
	}

	// Leap target years (2012, 2016) preserve Feb 29.
	for _, leapYear := range []int{2012, 2016} {
		proj := ProjectDate(leapNow, time.UTC, leapYear)
		if proj.Year != leapYear || proj.Month != time.February || proj.Day != 29 {
			t.Fatalf("%d projection = %+v, want %d-02-29", leapYear, proj, leapYear)
		}
		if proj.MonthDayLabel != "Feb 29" {
			t.Fatalf("%d MonthDayLabel = %q, want Feb 29", leapYear, proj.MonthDayLabel)
		}
	}
}

func TestProjectDateTimezonesAndJan1Rollover(t *testing.T) {
	ny := ParseLocation("America/New_York")
	tokyo := ParseLocation("Asia/Tokyo")

	// 2026-01-01 03:00 UTC is Dec 31, 2025 22:00 in New York and Jan 1, 2026 12:00 in Tokyo.
	instant := time.Date(2026, time.January, 1, 3, 0, 0, 0, time.UTC)

	nyProj := ProjectDate(instant, ny, 2013)
	if nyProj.Month != time.December || nyProj.Day != 31 || nyProj.DateLabel != "Dec 31, 2013" {
		t.Fatalf("NY projection = %+v, want Dec 31, 2013", nyProj)
	}
	// NY EST is UTC-5 in December, so 2013-12-31 00:00 EST == 2013-12-31 05:00 UTC.
	wantNYStart := time.Date(2013, time.December, 31, 5, 0, 0, 0, time.UTC)
	if !nyProj.StartUTC.Equal(wantNYStart) {
		t.Fatalf("NY StartUTC = %v, want %v", nyProj.StartUTC, wantNYStart)
	}

	tokyoProj := ProjectDate(instant, tokyo, 2013)
	if tokyoProj.Month != time.January || tokyoProj.Day != 1 || tokyoProj.DateLabel != "Jan 1, 2013" {
		t.Fatalf("Tokyo projection = %+v, want Jan 1, 2013", tokyoProj)
	}

	// Jan 1 rollover: FeedWindow on Jan 1, 2013 spans Dec 26, 2012 -> Jan 1, 2013.
	startUTC, endUTC := FeedWindow(instant, tokyo, 2013)
	wantStart := time.Date(2012, time.December, 26, 0, 0, 0, 0, tokyo).UTC()
	wantEnd := time.Date(2013, time.January, 1, 23, 59, 59, 999999999, tokyo).UTC()
	if !startUTC.Equal(wantStart) || !endUTC.Equal(wantEnd) {
		t.Fatalf("Tokyo Jan 1 FeedWindow = (%v, %v), want (%v, %v)", startUTC, endUTC, wantStart, wantEnd)
	}
}

func TestFeedWindowDSTTransitions(t *testing.T) {
	ny := ParseLocation("America/New_York")

	// Nov 4, 2013 (day after US fall-back DST on Nov 3, 2013).
	// Window should start Oct 29, 2013 00:00 EDT (UTC-4) and end Nov 4, 2013 23:59:59.999999999 EST (UTC-5).
	fallBackNow := time.Date(2026, time.November, 4, 14, 0, 0, 0, ny)
	startUTC, endUTC := FeedWindow(fallBackNow, ny, 2013)

	wantStart := time.Date(2013, time.October, 29, 4, 0, 0, 0, time.UTC)
	wantEnd := time.Date(2013, time.November, 5, 4, 59, 59, 999999999, time.UTC)
	if !startUTC.Equal(wantStart) || !endUTC.Equal(wantEnd) {
		t.Fatalf("Fall-back FeedWindow = (%v, %v), want (%v, %v)", startUTC, endUTC, wantStart, wantEnd)
	}

	// Mar 11, 2013 (day after US spring-forward DST on Mar 10, 2013).
	// Window should start Mar 5, 2013 00:00 EST (UTC-5) and end Mar 11, 2013 23:59:59.999999999 EDT (UTC-4).
	springNow := time.Date(2026, time.March, 11, 14, 0, 0, 0, ny)
	startUTC, endUTC = FeedWindow(springNow, ny, 2013)

	wantSpringStart := time.Date(2013, time.March, 5, 5, 0, 0, 0, time.UTC)
	wantSpringEnd := time.Date(2013, time.March, 12, 3, 59, 59, 999999999, time.UTC)
	if !startUTC.Equal(wantSpringStart) || !endUTC.Equal(wantSpringEnd) {
		t.Fatalf("Spring-forward FeedWindow = (%v, %v), want (%v, %v)", startUTC, endUTC, wantSpringStart, wantSpringEnd)
	}
}

func TestBucketForTime(t *testing.T) {
	ny := ParseLocation("America/New_York")
	// Real now: Jan 1, 2026 12:00 NY -> projected Jan 1, 2013.
	now := time.Date(2026, time.January, 1, 12, 0, 0, 0, ny)

	todayVid := time.Date(2013, time.January, 1, 23, 30, 0, 0, ny).UTC()
	bToday := BucketForTime(todayVid, now, ny, 2013)
	if bToday.Key != "today" || bToday.Label != "Today \u2014 Jan 1, 2013" {
		t.Fatalf("today bucket = %+v", bToday)
	}

	// Yesterday relative to Jan 1, 2013 is Dec 31, 2012.
	yesterdayVid := time.Date(2012, time.December, 31, 0, 15, 0, 0, ny).UTC()
	bYesterday := BucketForTime(yesterdayVid, now, ny, 2013)
	if bYesterday.Key != "yesterday" || bYesterday.Label != "Yesterday \u2014 Dec 31, 2012" {
		t.Fatalf("yesterday bucket = %+v", bYesterday)
	}

	earlierVid := time.Date(2012, time.December, 28, 18, 0, 0, 0, ny).UTC()
	bEarlier := BucketForTime(earlierVid, now, ny, 2013)
	if bEarlier.Key != "earlier" || bEarlier.Label != "Earlier this week" {
		t.Fatalf("earlier bucket = %+v", bEarlier)
	}
}

func TestDaysInMonthAndProjectSchedule(t *testing.T) {
	if got := DaysInMonth(2012, time.February); got != 29 {
		t.Fatalf("DaysInMonth(2012, Feb) = %d, want 29", got)
	}
	if got := DaysInMonth(2013, time.February); got != 28 {
		t.Fatalf("DaysInMonth(2013, Feb) = %d, want 28", got)
	}
	if got := DaysInMonth(2013, time.April); got != 30 {
		t.Fatalf("DaysInMonth(2013, Apr) = %d, want 30", got)
	}
	if got := DaysInMonth(2013, 0); got != 0 {
		t.Fatalf("DaysInMonth(2013, 0) = %d, want 0", got)
	}

	ny := ParseLocation("America/New_York")
	now := time.Date(2026, time.November, 27, 15, 0, 0, 0, ny)

	// Nil start/anchor falls back to ProjectDate.
	fallback := ProjectSchedule(now, ny, ReplaySchedule{TargetYear: 2013})
	wantFallback := ProjectDate(now, ny, 2013)
	if fallback.DateLabel != wantFallback.DateLabel || !fallback.StartUTC.Equal(wantFallback.StartUTC) {
		t.Fatalf("fallback ProjectSchedule = %+v, want %+v", fallback, wantFallback)
	}

	// Custom schedule starts on Jan 1, 2013 anchored on Nov 27, 2026 -> +0 days = Jan 1, 2013; +5 days = Jan 6, 2013.
	start := time.Date(2013, time.January, 1, 0, 0, 0, 0, time.UTC)
	anchor := time.Date(2026, time.November, 27, 0, 0, 0, 0, time.UTC)
	day0 := ProjectSchedule(now, ny, ReplaySchedule{TargetYear: 2013, StartDate: &start, AnchorDate: &anchor})
	if day0.Year != 2013 || day0.Month != time.January || day0.Day != 1 || day0.DateLabel != "Jan 1, 2013" {
		t.Fatalf("day0 = %+v, want Jan 1, 2013", day0)
	}

	day5 := ProjectSchedule(now.AddDate(0, 0, 5), ny, ReplaySchedule{TargetYear: 2013, StartDate: &start, AnchorDate: &anchor})
	if day5.DateLabel != "Jan 6, 2013" {
		t.Fatalf("day5 = %+v, want Jan 6, 2013", day5)
	}
	winStart, winEnd := FeedWindowForDate(day5)
	if !winStart.Equal(time.Date(2012, time.December, 31, 0, 0, 0, 0, ny).UTC()) || !winEnd.Equal(day5.EndUTC) {
		t.Fatalf("FeedWindowForDate(Jan 6, 2013) = (%v, %v)", winStart, winEnd)
	}
	if b := BucketForProjectedDate(time.Date(2013, time.January, 6, 12, 0, 0, 0, ny).UTC(), day5, ny); b.Key != "today" {
		t.Fatalf("BucketForProjectedDate today = %+v", b)
	}

	// Dec 31 -> Jan 1 next year rollover.
	yearEndStart := time.Date(2013, time.December, 30, 0, 0, 0, 0, time.UTC)
	rollover := ProjectSchedule(now.AddDate(0, 0, 3), time.UTC, ReplaySchedule{TargetYear: 2013, StartDate: &yearEndStart, AnchorDate: &anchor})
	if rollover.Year != 2014 || rollover.Month != time.January || rollover.Day != 2 {
		t.Fatalf("year-end rollover = %+v, want Jan 2, 2014", rollover)
	}

	// Leap year Feb 29 advances cleanly to Mar 1.
	leapStart := time.Date(2012, time.February, 29, 0, 0, 0, 0, time.UTC)
	leapNext := ProjectSchedule(now.AddDate(0, 0, 1), time.UTC, ReplaySchedule{TargetYear: 2012, StartDate: &leapStart, AnchorDate: &anchor})
	if leapNext.DateLabel != "Mar 1, 2012" {
		t.Fatalf("leapNext = %+v, want Mar 1, 2012", leapNext)
	}

	// Upper and lower clamping at MinYear..MaxYearFor(now).
	nearMaxStart := time.Date(2025, time.December, 20, 0, 0, 0, 0, time.UTC)
	upper := ProjectSchedule(now.AddDate(0, 0, 30), time.UTC, ReplaySchedule{TargetYear: 2025, StartDate: &nearMaxStart, AnchorDate: &anchor})
	maxYear := MaxYearFor(now.AddDate(0, 0, 30))
	if upper.Year != maxYear || upper.Month != time.December || upper.Day != 31 {
		t.Fatalf("upper clamp = %+v, want Dec 31, %d", upper, maxYear)
	}
	minStart := time.Date(2009, time.January, 5, 0, 0, 0, 0, time.UTC)
	lower := ProjectSchedule(now.AddDate(0, 0, -30), time.UTC, ReplaySchedule{TargetYear: 2009, StartDate: &minStart, AnchorDate: &anchor})
	if lower.Year != MinYear || lower.Month != time.January || lower.Day != 1 {
		t.Fatalf("lower clamp = %+v, want Jan 1, 2009", lower)
	}
}
