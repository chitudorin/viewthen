package digest

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/chitudorin/viewthen/internal/discovery"
	"github.com/chitudorin/viewthen/internal/store"
	"github.com/chitudorin/viewthen/internal/timeproj"
)

func TestGroupByChannelAndBuildSubject(t *testing.T) {
	t0 := time.Date(2013, 11, 24, 10, 0, 0, 0, time.UTC)
	videos := []store.FeedVideo{
		{
			ID:                  "vid_a1",
			ChannelID:           "UC_A",
			ChannelTitle:        "Alpha Channel",
			ChannelThumbnailURL: "https://example.com/a.jpg",
			Title:               "Older Alpha",
			PublishedAt:         t0,
			DurationSeconds:     90,
		},
		{
			ID:                  "vid_b1",
			ChannelID:           "UC_B",
			ChannelTitle:        "Beta\r\nChannel",
			ChannelThumbnailURL: "",
			Title:               "Beta Video\nInjected",
			PublishedAt:         t0.Add(2 * time.Hour),
			DurationSeconds:     305,
		},
		{
			ID:                  "vid_a2",
			ChannelID:           "UC_A",
			ChannelTitle:        "Alpha Channel",
			ChannelThumbnailURL: "https://example.com/a.jpg",
			Title:               "Latest Alpha",
			PublishedAt:         t0.Add(time.Hour),
			DurationSeconds:     180,
		},
		{
			ID:           "vid_a3",
			ChannelID:    "UC_A",
			ChannelTitle: "Alpha Channel",
			Title:        "Tiebreak Alpha",
			PublishedAt:  t0,
		},
	}

	groups := GroupByChannel(videos)
	if len(groups) != 2 {
		t.Fatalf("len(groups) = %d, want 2", len(groups))
	}

	// UC_B has the newest upload (t0+2h) -> first, ExtraCount = 0.
	if groups[0].ChannelID != "UC_B" || groups[0].Featured.ID != "vid_b1" || groups[0].ExtraCount != 0 || groups[0].TotalCount != 1 {
		t.Fatalf("groups[0] = %+v", groups[0])
	}
	// UC_A has 3 uploads, newest is vid_a2 (t0+1h) -> second, ExtraCount = 2.
	if groups[1].ChannelID != "UC_A" || groups[1].Featured.ID != "vid_a2" || groups[1].ExtraCount != 2 || groups[1].TotalCount != 3 {
		t.Fatalf("groups[1] = %+v", groups[1])
	}

	subjMulti := BuildSubject(groups, len(videos))
	if strings.ContainsAny(subjMulti, "\r\n\x00") {
		t.Fatalf("subject contains control chars: %q", subjMulti)
	}
	if !strings.Contains(subjMulti, "and more videos") {
		t.Fatalf("BuildSubject multi = %q, want 'and more videos'", subjMulti)
	}

	subjSingle := BuildSubject(groups[:1], 1)
	if strings.Contains(subjSingle, "and more videos") {
		t.Fatalf("BuildSubject single = %q, unexpected 'and more videos'", subjSingle)
	}
	if !strings.Contains(subjSingle, `Beta  Channel: "Beta Video Injected"`) {
		t.Fatalf("BuildSubject single = %q", subjSingle)
	}

	if emptySubj := BuildSubject(nil, 0); emptySubj != "Your ViewThen daily digest" {
		t.Fatalf("BuildSubject empty = %q", emptySubj)
	}
}

func TestRenderDigest_2013HTMLTextAndEscaping(t *testing.T) {
	loc := time.FixedZone("EST", -5*3600)
	now := time.Date(2026, 11, 24, 15, 0, 0, 0, time.UTC)
	projected := timeproj.ProjectDate(now, loc, 2013)

	videos := []store.FeedVideo{
		{
			ID:                  "ytVidOne111",
			ChannelID:           "UC_ONE",
			ChannelTitle:        "Channel One <script>alert(1)</script>",
			ChannelThumbnailURL: "https://yt3.ggpht.com/one.jpg",
			Title:               "First <script>xss</script> Upload",
			PublishedAt:         time.Date(2013, 11, 24, 18, 30, 0, 0, time.UTC),
			DurationSeconds:     245,
		},
		{
			ID:                  "ytVidOne222",
			ChannelID:           "UC_ONE",
			ChannelTitle:        "Channel One <script>alert(1)</script>",
			ChannelThumbnailURL: "https://yt3.ggpht.com/one.jpg",
			Title:               "Earlier Upload",
			PublishedAt:         time.Date(2013, 11, 24, 12, 0, 0, 0, time.UTC),
			DurationSeconds:     60,
		},
		{
			ID:                  "ytVidTwo111",
			ChannelID:           "UC_TWO",
			ChannelTitle:        "Channel Two",
			ChannelThumbnailURL: "", // omitted avatar when empty
			Title:               "Solo Upload",
			PublishedAt:         time.Date(2013, 11, 24, 14, 15, 0, 0, time.UTC),
			DurationSeconds:     3661,
		},
		{
			ID:                  "ytVidThree1",
			ChannelID:           "UC_THREE",
			ChannelTitle:        "Channel Three",
			ChannelThumbnailURL: "https://yt3.ggpht.com/three.jpg",
			Title:               "Third Channel Latest",
			PublishedAt:         time.Date(2013, 11, 24, 11, 0, 0, 0, time.UTC),
			DurationSeconds:     120,
		},
		{
			ID:                  "ytVidThree2",
			ChannelID:           "UC_THREE",
			ChannelTitle:        "Channel Three",
			ChannelThumbnailURL: "https://yt3.ggpht.com/three.jpg",
			Title:               "Third Channel Mid",
			PublishedAt:         time.Date(2013, 11, 24, 10, 0, 0, 0, time.UTC),
			DurationSeconds:     120,
		},
		{
			ID:                  "ytVidThree3",
			ChannelID:           "UC_THREE",
			ChannelTitle:        "Channel Three",
			ChannelThumbnailURL: "https://yt3.ggpht.com/three.jpg",
			Title:               "Third Channel Oldest",
			PublishedAt:         time.Date(2013, 11, 24, 9, 0, 0, 0, time.UTC),
			DurationSeconds:     120,
		},
	}

	disc := []discovery.Recommendation{
		{
			VideoID:         "discVid1111",
			VideoTitle:      "Discovery One",
			ChannelID:       "UC_D1",
			ChannelTitle:    "Disc Ch 1",
			DurationSeconds: 185,
			ViewCount:       1250000,
			Reason:          "Similar to channels you follow",
		},
		{
			VideoID:         "discVid2222",
			VideoTitle:      "Discovery Two",
			ChannelID:       "UC_D2",
			ChannelTitle:    "Disc Ch 2",
			DurationSeconds: 95,
			ViewCount:       4200,
			Reason:          "Same topic",
		},
		{
			VideoID:         "discVid3333",
			VideoTitle:      "Discovery Three",
			ChannelID:       "UC_D3",
			ChannelTitle:    "Disc Ch 3",
			DurationSeconds: 60,
			ViewCount:       800,
			Reason:          "Uploaded on this day",
		},
	}

	res, err := RenderDigest(RenderData{
		User: store.User{
			ID:          7,
			Email:       "viewer@example.com",
			DisplayName: "Viewer",
			Timezone:    "UTC",
		},
		Projected:      projected,
		Location:       loc,
		AppBaseURL:     "https://viewthen.example.com",
		UnsubscribeURL: "https://viewthen.example.com/digest/unsubscribe?token=abc",
		SettingsURL:    "https://viewthen.example.com/settings",
		Videos:         videos,
		Discovery:      disc,
	})
	if err != nil {
		t.Fatalf("RenderDigest: %v", err)
	}

	if res.VideoCount != 6 || len(res.Groups) != 3 {
		t.Fatalf("VideoCount=%d len(Groups)=%d, want 6 and 3", res.VideoCount, len(res.Groups))
	}

	// Security: raw <script> must be escaped in HTML.
	if strings.Contains(res.HTMLBody, "<script>") {
		t.Fatalf("HTMLBody contains unescaped <script> tag")
	}
	if !strings.Contains(res.HTMLBody, "&lt;script&gt;xss&lt;/script&gt;") {
		t.Fatalf("HTMLBody missing escaped video title")
	}

	// Option B header, 2-col table, pills (+ 1 video, + 2 videos), 3-col discovery, mqdefault.jpg, YouTube links.
	checks := []string{
		`width="26" height="19"`,
		`<span style="letter-spacing:-0.025em;">V</span>ie<span style="letter-spacing:-0.03em;">w</span>Then`,
		`Nov 24, 2013`,
		`width="50%" valign="top"`,
		`+ 1 video`,
		`+ 2 videos`,
		`https://i.ytimg.com/vi/ytVidOne111/mqdefault.jpg`,
		`https://www.youtube.com/watch?v=ytVidOne111`,
		`https://yt3.ggpht.com/one.jpg`,
		`Also uploaded on Nov 24, 2013...`,
		`width="33%" valign="top"`,
		`https://i.ytimg.com/vi/discVid1111/mqdefault.jpg`,
		`https://www.youtube.com/watch?v=discVid1111`,
		`1.2M views`,
		`Manage preferences`,
		`https://viewthen.example.com/digest/unsubscribe?token=abc`,
		`Not affiliated with YouTube.`,
		`https://www.youtube.com/t/terms`,
		`ViewThen (AGPLv3)`,
	}
	for _, want := range checks {
		if !strings.Contains(res.HTMLBody, want) {
			t.Errorf("HTMLBody missing %q", want)
		}
	}

	// Channel Two has no avatar -> no empty <img src="" ...>
	if strings.Contains(res.HTMLBody, `src=""`) {
		t.Errorf("HTMLBody rendered empty img src attribute")
	}

	// TextBody checks
	textChecks := []string{
		"ViewThen Daily Digest — Nov 24, 2013",
		"(+ 1 video)",
		"(+ 2 videos)",
		"https://www.youtube.com/watch?v=ytVidOne111",
		"Also uploaded on Nov 24, 2013...",
		"https://www.youtube.com/watch?v=discVid1111",
		"Manage preferences: https://viewthen.example.com/settings",
		"Unsubscribe: https://viewthen.example.com/digest/unsubscribe?token=abc",
	}
	for _, want := range textChecks {
		if !strings.Contains(res.TextBody, want) {
			t.Errorf("TextBody missing %q", want)
		}
	}
}

func TestUnsubscribeTokens(t *testing.T) {
	secret := "super-secret-signing-key"
	now := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)

	tok, err := SignUnsubscribeToken(secret, 42, now)
	if err != nil {
		t.Fatalf("SignUnsubscribeToken: %v", err)
	}

	uid, err := VerifyUnsubscribeToken(secret, tok, now.Add(30*24*time.Hour))
	if err != nil || uid != 42 {
		t.Fatalf("VerifyUnsubscribeToken valid = (%d, %v), want (42, nil)", uid, err)
	}

	// Tampered signature
	tampered := tok[:len(tok)-2] + "ff"
	if tampered == tok {
		tampered = tok[:len(tok)-2] + "00"
	}
	if _, err := VerifyUnsubscribeToken(secret, tampered, now); !errors.Is(err, ErrInvalidUnsubscribeToken) {
		t.Fatalf("tampered token err = %v, want ErrInvalidUnsubscribeToken", err)
	}

	// Wrong secret
	if _, err := VerifyUnsubscribeToken("other-secret", tok, now); !errors.Is(err, ErrInvalidUnsubscribeToken) {
		t.Fatalf("wrong secret err = %v, want ErrInvalidUnsubscribeToken", err)
	}

	// Empty / malformed
	for _, bad := range []string{"", "abc", "0.123.deadbeef", "42.123.nothex"} {
		if _, err := VerifyUnsubscribeToken(secret, bad, now); !errors.Is(err, ErrInvalidUnsubscribeToken) {
			t.Fatalf("bad token %q err = %v, want ErrInvalidUnsubscribeToken", bad, err)
		}
	}

	// Expired (> 365 days)
	if _, err := VerifyUnsubscribeToken(secret, tok, now.Add(365*24*time.Hour+time.Second)); !errors.Is(err, ErrExpiredUnsubscribeToken) {
		t.Fatalf("expired token err = %v, want ErrExpiredUnsubscribeToken", err)
	}
}
