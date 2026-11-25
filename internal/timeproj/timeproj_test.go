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
