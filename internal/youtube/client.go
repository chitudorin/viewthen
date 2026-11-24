package youtube

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	// DefaultBaseURL is the official YouTube Data API v3 endpoint root.
	DefaultBaseURL = "https://www.googleapis.com/youtube/v3"

	defaultHTTPTimeout = 15 * time.Second
	maxBatchIDs        = 50
	maxResponseBytes   = 8 << 20
)

// Config configures a YouTube Data API v3 Client.
type Config struct {
	BaseURL    string
	APIKey     string
	HTTPClient *http.Client
}

// Client calls official YouTube Data API v3 read endpoints (channels.list,
// playlistItems.list, videos.list). It intentionally never exposes search.list.
type Client struct {
	baseURL    string
	apiKey     string
	httpClient *http.Client
}

// NewClient constructs a YouTube Data API v3 Client with safe defaults.
func NewClient(cfg Config) *Client {
	baseURL := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	if baseURL == "" {
		baseURL = DefaultBaseURL
	}
	httpClient := cfg.HTTPClient
	if httpClient == nil {
		httpClient = &http.Client{Timeout: defaultHTTPTimeout}
	}
	return &Client{
		baseURL:    baseURL,
		apiKey:     strings.TrimSpace(cfg.APIKey),
		httpClient: httpClient,
	}
}

// APIError represents a non-200 error response from the YouTube Data API.
type APIError struct {
	StatusCode int
	Message    string
	Reason     string
}

// Error implements error.
func (e *APIError) Error() string {
	if e.Reason != "" {
		return fmt.Sprintf("youtube api error (%d, %s): %s", e.StatusCode, e.Reason, e.Message)
	}
	return fmt.Sprintf("youtube api error (%d): %s", e.StatusCode, e.Message)
}

// Channel holds parsed channel metadata from channels.list.
type Channel struct {
	ID                string
	Title             string
	PublishedAt       time.Time
	ThumbnailURL      string
	Country           string
	DefaultLanguage   string
	UploadsPlaylistID string
	VideoCount        int64
	SubscriberCount   int64
	TopicCategories   []string
}

// PlaylistItem holds a parsed uploads playlist item.
// PublishedAt is strictly sourced from contentDetails.videoPublishedAt.
type PlaylistItem struct {
	VideoID     string
	Title       string
	PublishedAt time.Time
}

// PlaylistItemsPage represents one page of results from playlistItems.list.
type PlaylistItemsPage struct {
	Items                     []PlaylistItem
	NextPageToken             string
	SkippedMissingPublishedAt int
}

// Video holds parsed video metadata from videos.list.
type Video struct {
	ID              string
	ChannelID       string
	Title           string
	PublishedAt     time.Time
	DurationSeconds int
	Definition      string
	HasCaptions     bool
	ViewCount       int64
}

// ListChannels fetches channel metadata in batches of up to 50 IDs via GET /channels.
func (c *Client) ListChannels(ctx context.Context, ids []string) ([]Channel, error) {
	chunks := chunkUniqueIDs(ids, maxBatchIDs)
	if len(chunks) == 0 {
		return nil, nil
	}

	var out []Channel
	for _, chunk := range chunks {
		q := url.Values{}
		q.Set("part", "snippet,contentDetails,statistics,topicDetails")
		q.Set("id", strings.Join(chunk, ","))

		var resp channelsListResponse
		if err := c.doGET(ctx, "/channels", q, &resp); err != nil {
			return nil, err
		}

		for _, item := range resp.Items {
			if strings.TrimSpace(item.ID) == "" {
				continue
			}
			var publishedAt time.Time
			if raw := strings.TrimSpace(item.Snippet.PublishedAt); raw != "" {
				parsed, err := time.Parse(time.RFC3339, raw)
				if err != nil {
					return nil, fmt.Errorf("parse channel %s publishedAt %q: %w", item.ID, raw, err)
				}
				publishedAt = parsed.UTC()
			}

			topics := make([]string, 0, len(item.TopicDetails.TopicCategories))
			for _, t := range item.TopicDetails.TopicCategories {
				if trimmed := strings.TrimSpace(t); trimmed != "" {
					topics = append(topics, trimmed)
				}
			}

			out = append(out, Channel{
				ID:                strings.TrimSpace(item.ID),
				Title:             strings.TrimSpace(item.Snippet.Title),
				PublishedAt:       publishedAt,
				ThumbnailURL:      pickThumbnailURL(item.Snippet.Thumbnails),
				Country:           strings.TrimSpace(item.Snippet.Country),
				DefaultLanguage:   strings.TrimSpace(item.Snippet.DefaultLanguage),
				UploadsPlaylistID: strings.TrimSpace(item.ContentDetails.RelatedPlaylists.Uploads),
				VideoCount:        int64(item.Statistics.VideoCount),
				SubscriberCount:   int64(item.Statistics.SubscriberCount),
				TopicCategories:   topics,
			})
		}
	}
	return out, nil
}

// ListPlaylistItems fetches one page of a playlist via GET /playlistItems.
// It strictly reads contentDetails.videoPublishedAt and never reads snippet.publishedAt.
func (c *Client) ListPlaylistItems(ctx context.Context, playlistID, pageToken string) (PlaylistItemsPage, error) {
	playlistID = strings.TrimSpace(playlistID)
	if playlistID == "" {
		return PlaylistItemsPage{}, errors.New("youtube: playlistID is required")
	}

	q := url.Values{}
	q.Set("part", "snippet,contentDetails")
	q.Set("maxResults", strconv.Itoa(maxBatchIDs))
	q.Set("playlistId", playlistID)
	if strings.TrimSpace(pageToken) != "" {
		q.Set("pageToken", strings.TrimSpace(pageToken))
	}

	var resp playlistItemsListResponse
	if err := c.doGET(ctx, "/playlistItems", q, &resp); err != nil {
		return PlaylistItemsPage{}, err
	}

	page := PlaylistItemsPage{
		NextPageToken: strings.TrimSpace(resp.NextPageToken),
	}

	for _, item := range resp.Items {
		videoID := strings.TrimSpace(item.ContentDetails.VideoID)
		if videoID == "" {
			videoID = strings.TrimSpace(item.Snippet.ResourceID.VideoID)
		}
		rawPub := strings.TrimSpace(item.ContentDetails.VideoPublishedAt)
		if videoID == "" || rawPub == "" {
			page.SkippedMissingPublishedAt++
			continue
		}
		pubAt, err := time.Parse(time.RFC3339, rawPub)
		if err != nil {
			page.SkippedMissingPublishedAt++
			continue
		}
		page.Items = append(page.Items, PlaylistItem{
			VideoID:     videoID,
			Title:       strings.TrimSpace(item.Snippet.Title),
			PublishedAt: pubAt.UTC(),
		})
	}

	return page, nil
}

// ListVideos fetches video metadata in batches of up to 50 IDs via GET /videos.
func (c *Client) ListVideos(ctx context.Context, ids []string) ([]Video, error) {
	chunks := chunkUniqueIDs(ids, maxBatchIDs)
	if len(chunks) == 0 {
		return nil, nil
	}

	var out []Video
	for _, chunk := range chunks {
		q := url.Values{}
		q.Set("part", "snippet,contentDetails,statistics")
		q.Set("id", strings.Join(chunk, ","))

		var resp videosListResponse
		if err := c.doGET(ctx, "/videos", q, &resp); err != nil {
			return nil, err
		}

		for _, item := range resp.Items {
			id := strings.TrimSpace(item.ID)
			if id == "" {
				continue
			}

			var pubAt time.Time
			if raw := strings.TrimSpace(item.Snippet.PublishedAt); raw != "" {
				parsed, err := time.Parse(time.RFC3339, raw)
				if err != nil {
					return nil, fmt.Errorf("parse video %s publishedAt %q: %w", id, raw, err)
				}
				pubAt = parsed.UTC()
			}

			durationSec := 0
			if rawDur := strings.TrimSpace(item.ContentDetails.Duration); rawDur != "" {
				parsedDur, err := ParseISO8601Duration(rawDur)
				if err != nil {
					return nil, fmt.Errorf("parse video %s duration %q: %w", id, rawDur, err)
				}
				durationSec = parsedDur
			}

			out = append(out, Video{
				ID:              id,
				ChannelID:       strings.TrimSpace(item.Snippet.ChannelID),
				Title:           strings.TrimSpace(item.Snippet.Title),
				PublishedAt:     pubAt,
				DurationSeconds: durationSec,
				Definition:      strings.ToLower(strings.TrimSpace(item.ContentDetails.Definition)),
				HasCaptions:     strings.EqualFold(strings.TrimSpace(item.ContentDetails.Caption), "true"),
				ViewCount:       int64(item.Statistics.ViewCount),
			})
		}
	}
	return out, nil
}

func (c *Client) doGET(ctx context.Context, path string, query url.Values, dst any) error {
	if c.apiKey == "" {
		return errors.New("youtube: API key is required")
	}
	endpoint := c.baseURL + path
	u, err := url.Parse(endpoint)
	if err != nil {
		return fmt.Errorf("youtube: invalid endpoint %q: %w", path, err)
	}
	q := url.Values{}
	for k, vals := range query {
		q[k] = vals
	}
	q.Set("key", c.apiKey)
	u.RawQuery = q.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return fmt.Errorf("youtube: build request for %s: %w", path, err)
	}
	req.Header.Set("Accept", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		inner := err
		var uerr *url.Error
		for errors.As(inner, &uerr) {
			inner = uerr.Err
		}
		return fmt.Errorf("youtube: request %s failed: %w", path, inner)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return fmt.Errorf("youtube: read response for %s: %w", path, err)
	}

	if resp.StatusCode != http.StatusOK {
		return parseAPIError(resp.StatusCode, body)
	}

	if err := json.Unmarshal(body, dst); err != nil {
		return fmt.Errorf("youtube: decode response for %s: %w", path, err)
	}
	return nil
}

func parseAPIError(statusCode int, body []byte) error {
	var envelope struct {
		Error struct {
			Message string `json:"message"`
			Errors  []struct {
				Reason string `json:"reason"`
			} `json:"errors"`
		} `json:"error"`
	}
	_ = json.Unmarshal(body, &envelope)
	msg := strings.TrimSpace(envelope.Error.Message)
	if msg == "" {
		msg = http.StatusText(statusCode)
	}
	reason := ""
	if len(envelope.Error.Errors) > 0 {
		reason = strings.TrimSpace(envelope.Error.Errors[0].Reason)
	}
	return &APIError{
		StatusCode: statusCode,
		Message:    msg,
		Reason:     reason,
	}
}

func chunkUniqueIDs(ids []string, size int) [][]string {
	if size <= 0 {
		size = maxBatchIDs
	}
	seen := make(map[string]struct{}, len(ids))
	clean := make([]string, 0, len(ids))
	for _, id := range ids {
		trimmed := strings.TrimSpace(id)
		if trimmed == "" {
			continue
		}
		if _, dup := seen[trimmed]; dup {
			continue
		}
		seen[trimmed] = struct{}{}
		clean = append(clean, trimmed)
	}
	if len(clean) == 0 {
		return nil
	}
	chunks := make([][]string, 0, (len(clean)+size-1)/size)
	for i := 0; i < len(clean); i += size {
		end := i + size
		if end > len(clean) {
			end = len(clean)
		}
		chunks = append(chunks, clean[i:end])
	}
	return chunks
}

func pickThumbnailURL(t thumbnailSet) string {
	for _, candidate := range []string{t.Medium.URL, t.High.URL, t.Default.URL} {
		if trimmed := strings.TrimSpace(candidate); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

type flexInt64 int64

func (f *flexInt64) UnmarshalJSON(data []byte) error {
	s := strings.TrimSpace(string(data))
	if s == "" || s == "null" {
		*f = 0
		return nil
	}
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		s = s[1 : len(s)-1]
	}
	s = strings.TrimSpace(s)
	if s == "" {
		*f = 0
		return nil
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return err
	}
	*f = flexInt64(n)
	return nil
}

type thumbnail struct {
	URL string `json:"url"`
}

type thumbnailSet struct {
	Default thumbnail `json:"default"`
	Medium  thumbnail `json:"medium"`
	High    thumbnail `json:"high"`
}

type channelsListResponse struct {
	Items []struct {
		ID      string `json:"id"`
		Snippet struct {
			Title           string       `json:"title"`
			PublishedAt     string       `json:"publishedAt"`
			Thumbnails      thumbnailSet `json:"thumbnails"`
			Country         string       `json:"country"`
			DefaultLanguage string       `json:"defaultLanguage"`
		} `json:"snippet"`
		ContentDetails struct {
			RelatedPlaylists struct {
				Uploads string `json:"uploads"`
			} `json:"relatedPlaylists"`
		} `json:"contentDetails"`
		Statistics struct {
			VideoCount      flexInt64 `json:"videoCount"`
			SubscriberCount flexInt64 `json:"subscriberCount"`
		} `json:"statistics"`
		TopicDetails struct {
			TopicCategories []string `json:"topicCategories"`
		} `json:"topicDetails"`
	} `json:"items"`
}

// Note: playlistItemSnippet intentionally omits snippet.publishedAt so the client
// can never read the playlist-addition timestamp instead of contentDetails.videoPublishedAt.
type playlistItemsListResponse struct {
	NextPageToken string `json:"nextPageToken"`
	Items         []struct {
		Snippet struct {
			Title      string `json:"title"`
			ResourceID struct {
				VideoID string `json:"videoId"`
			} `json:"resourceId"`
		} `json:"snippet"`
		ContentDetails struct {
			VideoID          string `json:"videoId"`
			VideoPublishedAt string `json:"videoPublishedAt"`
		} `json:"contentDetails"`
	} `json:"items"`
}

type videosListResponse struct {
	Items []struct {
		ID      string `json:"id"`
		Snippet struct {
			ChannelID   string `json:"channelId"`
			Title       string `json:"title"`
			PublishedAt string `json:"publishedAt"`
		} `json:"snippet"`
		ContentDetails struct {
			Duration   string `json:"duration"`
			Definition string `json:"definition"`
			Caption    string `json:"caption"`
		} `json:"contentDetails"`
		Statistics struct {
			ViewCount flexInt64 `json:"viewCount"`
		} `json:"statistics"`
	} `json:"items"`
}
