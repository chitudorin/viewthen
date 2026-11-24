package youtube

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func jsonResponse(status int, payload any) (*http.Response, error) {
	data, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(bytes.NewReader(data)),
	}, nil
}

func TestParseISO8601Duration(t *testing.T) {
	cases := []struct {
		raw     string
		want    int
		wantErr bool
	}{
		{raw: "PT4M13S", want: 253},
		{raw: "PT1H2M3S", want: 3723},
		{raw: "PT0S", want: 0},
		{raw: "P0D", want: 0},
		{raw: "P0DT0S", want: 0},
		{raw: "P1DT2H3M4S", want: 93784},
		{raw: "P2W", want: 2 * 7 * 86400},
		{raw: "PT45S", want: 45},
		{raw: "PT12M", want: 720},
		{raw: "PT3H", want: 10800},
		{raw: "", wantErr: true},
		{raw: "P", wantErr: true},
		{raw: "PT", wantErr: true},
		{raw: "4M13S", wantErr: true},
		{raw: "PT-5S", wantErr: true},
		{raw: "PT1X", wantErr: true},
		{raw: "PT4M13", wantErr: true},
	}

	for _, tc := range cases {
		got, err := ParseISO8601Duration(tc.raw)
		if tc.wantErr {
			if err == nil {
				t.Errorf("ParseISO8601Duration(%q) = %d, want error", tc.raw, got)
			}
			continue
		}
		if err != nil {
			t.Errorf("ParseISO8601Duration(%q) unexpected error: %v", tc.raw, err)
			continue
		}
		if got != tc.want {
			t.Errorf("ParseISO8601Duration(%q) = %d, want %d", tc.raw, got, tc.want)
		}
	}
}

func TestFormatDuration(t *testing.T) {
	cases := []struct {
		sec  int
		want string
	}{
		{sec: -5, want: "0:00"},
		{sec: 0, want: "0:00"},
		{sec: 7, want: "0:07"},
		{sec: 65, want: "1:05"},
		{sec: 253, want: "4:13"},
		{sec: 3723, want: "1:02:03"},
	}
	for _, tc := range cases {
		if got := FormatDuration(tc.sec); got != tc.want {
			t.Errorf("FormatDuration(%d) = %q, want %q", tc.sec, got, tc.want)
		}
	}
}

func TestListChannelsChunkingAndParsing(t *testing.T) {
	var batchSizes []int
	httpClient := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if r.URL.Path != "/youtube/v3/channels" {
				t.Fatalf("unexpected path %s", r.URL.Path)
			}
			q := r.URL.Query()
			if q.Get("key") != "yt-test-key" {
				t.Fatalf("unexpected key %q", q.Get("key"))
			}
			if q.Get("part") != "snippet,contentDetails,statistics,topicDetails" {
				t.Fatalf("unexpected part %q", q.Get("part"))
			}
			ids := strings.Split(q.Get("id"), ",")
			batchSizes = append(batchSizes, len(ids))

			items := make([]map[string]any, 0, len(ids))
			for _, id := range ids {
				items = append(items, map[string]any{
					"id": id,
					"snippet": map[string]any{
						"title":           "Title " + id,
						"publishedAt":     "2011-05-14T12:34:56Z",
						"country":         "US",
						"defaultLanguage": "en",
						"thumbnails": map[string]any{
							"default": map[string]string{"url": "https://yt3.ggpht.com/" + id + "/default.jpg"},
							"medium":  map[string]string{"url": "https://yt3.ggpht.com/" + id + "/mq.jpg"},
						},
					},
					"contentDetails": map[string]any{
						"relatedPlaylists": map[string]string{
							"uploads": "UU" + strings.TrimPrefix(id, "UC"),
						},
					},
					"statistics": map[string]any{
						"videoCount":      "420",
						"subscriberCount": "95000",
					},
					"topicDetails": map[string]any{
						"topicCategories": []string{"https://en.wikipedia.org/wiki/Science"},
					},
				})
			}
			return jsonResponse(http.StatusOK, map[string]any{"items": items})
		}),
	}

	c := NewClient(Config{
		BaseURL:    "https://mock.youtube.test/youtube/v3",
		APIKey:     "yt-test-key",
		HTTPClient: httpClient,
	})

	// Empty slice makes zero requests.
	empty, err := c.ListChannels(context.Background(), nil)
	if err != nil || len(empty) != 0 {
		t.Fatalf("empty ListChannels = (%v, %v)", empty, err)
	}

	var ids []string
	for i := 0; i < 65; i++ {
		ids = append(ids, fmt.Sprintf("UC_%03d", i))
	}
	// Add duplicate and blank IDs to verify deduplication.
	ids = append(ids, "UC_000", "  ", "")

	channels, err := c.ListChannels(context.Background(), ids)
	if err != nil {
		t.Fatalf("ListChannels failed: %v", err)
	}
	if len(channels) != 65 {
		t.Fatalf("len(channels) = %d, want 65", len(channels))
	}
	if len(batchSizes) != 2 || batchSizes[0] != 50 || batchSizes[1] != 15 {
		t.Fatalf("batchSizes = %v, want [50 15]", batchSizes)
	}
	first := channels[0]
	if first.Title != "Title UC_000" || first.UploadsPlaylistID != "UU_000" ||
		first.ThumbnailURL != "https://yt3.ggpht.com/UC_000/mq.jpg" ||
		first.Country != "US" || first.DefaultLanguage != "en" ||
		first.VideoCount != 420 || first.SubscriberCount != 95000 ||
		len(first.TopicCategories) != 1 || first.PublishedAt.Year() != 2011 {
		t.Fatalf("unexpected first channel: %+v", first)
	}
}

func TestListPlaylistItemsUsesVideoPublishedAtAndSkipsMissing(t *testing.T) {
	httpClient := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if r.URL.Path != "/youtube/v3/playlistItems" {
				t.Fatalf("unexpected path %s", r.URL.Path)
			}
			q := r.URL.Query()
			if q.Get("part") != "snippet,contentDetails" || q.Get("maxResults") != "50" ||
				q.Get("playlistId") != "UU_TEST" || q.Get("pageToken") != "tok_1" {
				t.Fatalf("unexpected query params: %v", q)
			}

			return jsonResponse(http.StatusOK, map[string]any{
				"nextPageToken": "tok_2",
				"items": []map[string]any{
					{
						"snippet": map[string]any{
							"title":       "Valid Video",
							"publishedAt": "2025-01-01T00:00:00Z", // playlist add time — MUST BE IGNORED
							"resourceId":  map[string]string{"videoId": "vid_1"},
						},
						"contentDetails": map[string]any{
							"videoId":          "vid_1",
							"videoPublishedAt": "2012-08-19T14:00:00Z", // real upload time
						},
					},
					{
						"snippet": map[string]any{
							"title":       "Private or Deleted Video",
							"publishedAt": "2024-02-01T00:00:00Z",
							"resourceId":  map[string]string{"videoId": "vid_missing"},
						},
						"contentDetails": map[string]any{
							"videoId": "vid_missing",
							// missing videoPublishedAt
						},
					},
				},
			})
		}),
	}

	c := NewClient(Config{BaseURL: "https://mock.youtube.test/youtube/v3", APIKey: "yt-test-key", HTTPClient: httpClient})
	page, err := c.ListPlaylistItems(context.Background(), "UU_TEST", "tok_1")
	if err != nil {
		t.Fatalf("ListPlaylistItems failed: %v", err)
	}
	if page.NextPageToken != "tok_2" {
		t.Fatalf("NextPageToken = %q, want tok_2", page.NextPageToken)
	}
	if page.SkippedMissingPublishedAt != 1 {
		t.Fatalf("SkippedMissingPublishedAt = %d, want 1", page.SkippedMissingPublishedAt)
	}
	if len(page.Items) != 1 || page.Items[0].VideoID != "vid_1" {
		t.Fatalf("unexpected items: %+v", page.Items)
	}
	wantPub := time.Date(2012, 8, 19, 14, 0, 0, 0, time.UTC)
	if !page.Items[0].PublishedAt.Equal(wantPub) {
		t.Fatalf("PublishedAt = %v, want %v (must come from contentDetails.videoPublishedAt)", page.Items[0].PublishedAt, wantPub)
	}
}

func TestListVideosChunkingAndParsing(t *testing.T) {
	var batchSizes []int
	httpClient := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if r.URL.Path != "/youtube/v3/videos" {
				t.Fatalf("unexpected path %s", r.URL.Path)
			}
			q := r.URL.Query()
			if q.Get("part") != "snippet,contentDetails,statistics" {
				t.Fatalf("unexpected part %q", q.Get("part"))
			}
			ids := strings.Split(q.Get("id"), ",")
			batchSizes = append(batchSizes, len(ids))

			items := make([]map[string]any, 0, len(ids))
			for _, id := range ids {
				items = append(items, map[string]any{
					"id": id,
					"snippet": map[string]any{
						"channelId":   "UC_CHAN",
						"title":       "Video " + id,
						"publishedAt": "2013-06-15T10:20:30Z",
					},
					"contentDetails": map[string]any{
						"duration":   "PT4M13S",
						"definition": "hd",
						"caption":    "true",
					},
					"statistics": map[string]any{
						"viewCount": "123456",
					},
				})
			}
			return jsonResponse(http.StatusOK, map[string]any{"items": items})
		}),
	}

	c := NewClient(Config{BaseURL: "https://mock.youtube.test/youtube/v3", APIKey: "yt-test-key", HTTPClient: httpClient})
	var ids []string
	for i := 0; i < 55; i++ {
		ids = append(ids, fmt.Sprintf("v_%02d", i))
	}
	videos, err := c.ListVideos(context.Background(), ids)
	if err != nil {
		t.Fatalf("ListVideos failed: %v", err)
	}
	if len(videos) != 55 {
		t.Fatalf("len(videos) = %d, want 55", len(videos))
	}
	if len(batchSizes) != 2 || batchSizes[0] != 50 || batchSizes[1] != 5 {
		t.Fatalf("batchSizes = %v, want [50 5]", batchSizes)
	}
	v := videos[0]
	if v.ChannelID != "UC_CHAN" || v.Title != "Video v_00" || v.DurationSeconds != 253 ||
		v.Definition != "hd" || !v.HasCaptions || v.ViewCount != 123456 || v.PublishedAt.Year() != 2013 {
		t.Fatalf("unexpected parsed video: %+v", v)
	}
}

func TestClientErrorHandlingRedactsAPIKey(t *testing.T) {
	failTransport := false
	httpClient := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if failTransport {
				return nil, &url.Error{
					Op:  "Get",
					URL: r.URL.String(),
					Err: errors.New("connection refused"),
				}
			}
			return jsonResponse(http.StatusForbidden, map[string]any{
				"error": map[string]any{
					"message": "quota exceeded",
					"errors":  []map[string]string{{"reason": "quotaExceeded"}},
				},
			})
		}),
	}

	c := NewClient(Config{BaseURL: "https://mock.youtube.test/youtube/v3", APIKey: "super-secret-yt-key", HTTPClient: httpClient})
	_, err := c.ListChannels(context.Background(), []string{"UC_1"})
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("expected *APIError, got %v", err)
	}
	if apiErr.StatusCode != http.StatusForbidden || apiErr.Reason != "quotaExceeded" {
		t.Fatalf("unexpected APIError: %+v", apiErr)
	}

	// Transport failure must never leak API key in error text.
	failTransport = true
	_, err = c.ListVideos(context.Background(), []string{"vid_1"})
	if err == nil {
		t.Fatal("expected transport error")
	}
	if strings.Contains(err.Error(), "super-secret-yt-key") {
		t.Fatalf("error leaked API key: %v", err)
	}
}

func TestClientNeverCallsSearchEndpoint(t *testing.T) {
	// 1. Structural check: Client exposes no Search method.
	clientType := reflect.TypeOf(&Client{})
	for i := 0; i < clientType.NumMethod(); i++ {
		name := clientType.Method(i).Name
		if strings.Contains(strings.ToLower(name), "search") {
			t.Fatalf("forbidden search method found on youtube.Client: %s", name)
		}
	}

	// 2. Runtime HTTP check across all supported client operations.
	var calledPaths []string
	httpClient := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			calledPaths = append(calledPaths, r.URL.Path)
			if strings.Contains(r.URL.Path, "search") {
				t.Fatalf("forbidden /search endpoint called: %s", r.URL.String())
			}
			return jsonResponse(http.StatusOK, map[string]any{"items": []any{}})
		}),
	}

	c := NewClient(Config{BaseURL: "https://mock.youtube.test/youtube/v3", APIKey: "yt-test-key", HTTPClient: httpClient})
	if _, err := c.ListChannels(context.Background(), []string{"UC_1"}); err != nil {
		t.Fatalf("ListChannels: %v", err)
	}
	if _, err := c.ListPlaylistItems(context.Background(), "UU_1", ""); err != nil {
		t.Fatalf("ListPlaylistItems: %v", err)
	}
	if _, err := c.ListVideos(context.Background(), []string{"vid_1"}); err != nil {
		t.Fatalf("ListVideos: %v", err)
	}
	if len(calledPaths) != 3 {
		t.Fatalf("calledPaths = %v, want 3 calls", calledPaths)
	}
}
