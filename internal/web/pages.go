package web

import (
	"context"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/chitudorin/viewthen/internal/auth"
	"github.com/chitudorin/viewthen/internal/discovery"
	"github.com/chitudorin/viewthen/internal/entitlements"
	"github.com/chitudorin/viewthen/internal/store"
	"github.com/chitudorin/viewthen/internal/timeproj"
)

// FeedStore defines the store queries required by SSR pages and interactive endpoints.
type FeedStore interface {
	ListPublicTrendingVideos(ctx context.Context, projected timeproj.ProjectedDate, limit int) ([]store.FeedVideo, error)
	ListActiveChannelsForYear(ctx context.Context, projected timeproj.ProjectedDate, limit int) ([]store.YearChannel, error)
	ListUserFeedVideos(ctx context.Context, q store.FeedQuery) ([]store.FeedVideo, error)
	CountUserWatchLater(ctx context.Context, userID int64) (int, error)
	ListUserSubscriptions(ctx context.Context, userID int64) ([]store.Channel, error)
	GetUserIndexingStatus(ctx context.Context, userID int64) (store.IndexingStatus, error)
	SetWatchState(ctx context.Context, userID int64, videoID string, watched, hidden bool) error
	ToggleWatchLater(ctx context.Context, userID int64, videoID string) (bool, error)
	UpdateUserYear(ctx context.Context, userID int64, year int16) (store.User, error)
	UpdateUserPreferences(ctx context.Context, p store.UpdateUserPreferencesParams) (store.User, error)
	RotateRSSToken(ctx context.Context, userID int64) (string, error)
}

var commonTimezones = []string{
	"UTC",
	"America/New_York",
	"America/Chicago",
	"America/Denver",
	"America/Los_Angeles",
	"America/Toronto",
	"America/Sao_Paulo",
	"Europe/London",
	"Europe/Paris",
	"Europe/Berlin",
	"Europe/Bucharest",
	"Asia/Tokyo",
	"Asia/Seoul",
	"Asia/Singapore",
	"Australia/Sydney",
}

// FooterLink represents an extra link rendered in the sidebar footer.
type FooterLink struct {
	Label    string
	Href     string
	Page     string
	External bool
}

type pageView struct {
	Title             string
	Page              string
	CSRFToken         string
	IsAuthenticated   bool
	User              store.User
	DisplayName       string
	UserInitial       string
	PlanLabel         string
	IsPaid            bool
	DevLogin          bool
	UpgradeURL        string
	ShowSearch        bool
	SearchQuery       string
	ActiveFilter      string
	ActiveChannelID   string
	ViewMode          string
	RSSURL            string
	CanUseRSS         bool
	DigestHourLabel   string
	Years             []int
	SelectedYear      int
	WatchLaterCount   int
	WatchLaterTabHref string
	Subscriptions     []subChannelView
	FooterLinks       []FooterLink
	HeadExtraHTML     template.HTML
}

type videoCardView struct {
	ID                  string
	Title               string
	ChannelID           string
	ChannelTitle        string
	ChannelThumbnailURL string
	ChannelFilterHref   string
	DurationText        string
	ViewCountText       string
	PublishedText       string
	Watched             bool
	InWatchLater        bool
}

type popularChannelView struct {
	ID           string
	Title        string
	ThumbnailURL string
	MetaText     string
}

type subChannelView struct {
	ID           string
	Title        string
	ThumbnailURL string
	IndexStatus  string
	FilterHref   string
	IsActive     bool
}

type feedGroupView struct {
	Label  string
	Videos []videoCardView
}

type discoveryCardView struct {
	VideoID       string
	VideoTitle    string
	ChannelID     string
	ChannelTitle  string
	DurationText  string
	ViewCountText string
	Reason        string
}

type landingData struct {
	pageView
	ProjectedDateLabel string
	HeroMain           *videoCardView
	HeroSide           []videoCardView
	CarouselVideos     []videoCardView
	ActiveChannels     []popularChannelView
}

type subscriptionsData struct {
	pageView
	ProjectedMonthDay  string
	ProjectedDateLabel string
	AllReady           bool
	NeedsPoll          bool
	StatusSummary      string
	ActiveChannelName  string
	FeedGroups         []feedGroupView
	Discovery          []discoveryCardView
	DigestStatusText   string
	CanUseDigest       bool
	ClearChannelHref   string
	AllTabHref         string
	UnwatchedTabHref   string
	ListViewHref       string
	GridViewHref       string
}

type monthOption struct {
	Number int
	Name   string
}

type settingsData struct {
	pageView
	Saved              bool
	ErrorMsg           string
	ReplayDateMode     string
	ReplayStartMonth   int
	ReplayStartDay     int
	ProjectedDateLabel string
	ReplayStartLabel   string
	Months             []monthOption
	Days               []int
	Timezones          []string
	CurrentTimezone    string
	DigestEnabled      bool
	DigestHour         int16
	Hours              []int
	CanUseDigest       bool
	ChannelCap         int
	RSSDeniedMsg       string
	DigestDeniedMsg    string
	SettingsExtraHTML  template.HTML
}

func (s *Server) userEntitlement(ctx context.Context, user store.User) entitlements.Entitlement {
	return entitlements.Resolve(ctx, s.policy, entitlements.UserInfo{
		ID:          user.ID,
		Email:       user.Email,
		DisplayName: user.DisplayName,
		Plan:        user.Plan,
	})
}

type customPageData struct {
	pageView
	BodyHTML template.HTML
}

func (s *Server) basePageView(r *http.Request, page, title string) pageView {
	pv := pageView{
		Title:         title,
		Page:          page,
		CSRFToken:     auth.CSRFToken(r, s.sessionSecret),
		DevLogin:      s.devLogin,
		Years:         timeproj.SupportedYears(s.now()),
		FooterLinks:   s.footerLinks,
		HeadExtraHTML: s.headExtraHTML,
	}

	user, ok := auth.UserFromContext(r.Context())
	if !ok {
		return pv
	}

	pv.IsAuthenticated = true
	pv.User = user
	pv.DisplayName = strings.TrimSpace(user.DisplayName)
	if pv.DisplayName == "" {
		pv.DisplayName = user.Email
	}
	if pv.DisplayName != "" {
		pv.UserInitial = strings.ToUpper(string([]rune(pv.DisplayName)[0]))
	} else {
		pv.UserInitial = "U"
	}
	ent := s.userEntitlement(r.Context(), user)
	pv.IsPaid = ent.IsPaid
	pv.PlanLabel = ent.PlanLabel
	pv.UpgradeURL = ent.UpgradeURL
	pv.CanUseRSS = ent.CanUseRSS
	if pv.CanUseRSS && user.RSSToken != "" {
		base := strings.TrimRight(s.appBaseURL, "/")
		pv.RSSURL = base + "/rss/" + url.PathEscape(user.RSSToken) + ".xml"
	}
	pv.DigestHourLabel = fmt.Sprintf("%02d:00", user.DigestHour)
	return pv
}

func (s *Server) renderPage(w http.ResponseWriter, name string, data any, cachePrivate bool) {
	tmpl, ok := s.templates[name]
	if !ok {
		s.logger.Error("template not found", "template", name)
		http.Error(w, "template not found", http.StatusInternalServerError)
		return
	}
	var buf strings.Builder
	if err := tmpl.ExecuteTemplate(&buf, "layout", data); err != nil {
		s.logger.Error("render page failed", "template", name, "err", err)
		http.Error(w, "failed to render page", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if cachePrivate {
		w.Header().Set("Cache-Control", "no-store")
	} else {
		w.Header().Set("Cache-Control", "public, max-age=60")
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(buf.String()))
}

func (s *Server) buildPublicYearData(r *http.Request, page, title string, year int) (landingData, error) {
	pv := s.basePageView(r, page, title)
	pv.SelectedYear = year
	loc := time.UTC
	if pv.IsAuthenticated && pv.User.Timezone != "" {
		loc = timeproj.ParseLocation(pv.User.Timezone)
	}
	projected := timeproj.ProjectDate(s.now(), loc, year)

	var heroMain *videoCardView
	var heroSide []videoCardView
	var carousel []videoCardView
	var activeChannels []popularChannelView

	if s.feedStore != nil {
		videos, err := s.feedStore.ListPublicTrendingVideos(r.Context(), projected, 16)
		if err != nil {
			return landingData{}, fmt.Errorf("load trending videos: %w", err)
		}
		cards := toVideoCards(videos, "", time.UTC)
		if len(cards) > 0 {
			c := cards[0]
			heroMain = &c
		}
		if len(cards) > 1 {
			end := len(cards)
			if end > 5 {
				end = 5
			}
			heroSide = cards[1:end]
		}
		if len(cards) > 5 {
			carousel = cards[5:]
		}

		yearChannels, err := s.feedStore.ListActiveChannelsForYear(r.Context(), projected, 8)
		if err != nil {
			return landingData{}, fmt.Errorf("load active channels: %w", err)
		}
		activeChannels = toActiveChannels(yearChannels, year)
	}

	return landingData{
		pageView:           pv,
		ProjectedDateLabel: projected.DateLabel,
		HeroMain:           heroMain,
		HeroSide:           heroSide,
		CarouselVideos:     carousel,
		ActiveChannels:     activeChannels,
	}, nil
}

func (s *Server) handleLanding(w http.ResponseWriter, r *http.Request) {
	if _, ok := auth.UserFromContext(r.Context()); ok {
		http.Redirect(w, r, "/subscriptions", http.StatusSeeOther)
		return
	}

	year := timeproj.DefaultYear
	explicitYear := false
	if rawYear := strings.TrimSpace(r.URL.Query().Get("year")); rawYear != "" {
		if y, err := strconv.Atoi(rawYear); err == nil && timeproj.ValidYearAt(y, s.now()) {
			year = y
			explicitYear = true
		}
	}

	title := "ViewThen — Relive YouTube from a past year"
	if explicitYear {
		title = fmt.Sprintf("Trending in %d — ViewThen", year)
	}
	data, err := s.buildPublicYearData(r, "landing", title, year)
	if err != nil {
		s.logger.Error("load landing page failed", "err", err)
		http.Error(w, "failed to load trending videos", http.StatusInternalServerError)
		return
	}
	s.renderPage(w, "landing.html", data, data.IsAuthenticated)
}

func (s *Server) handleEraQueryRedirect(w http.ResponseWriter, r *http.Request) {
	if _, ok := auth.UserFromContext(r.Context()); ok {
		http.Redirect(w, r, "/subscriptions", http.StatusSeeOther)
		return
	}
	raw := strings.TrimSpace(r.URL.Query().Get("year"))
	if raw == "" {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	y, err := strconv.Atoi(raw)
	if err != nil || !timeproj.ValidYearAt(y, s.now()) {
		http.NotFound(w, r)
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/era/%d", y), http.StatusSeeOther)
}

func (s *Server) handleEraPage(w http.ResponseWriter, r *http.Request) {
	if _, ok := auth.UserFromContext(r.Context()); ok {
		http.Redirect(w, r, "/subscriptions", http.StatusSeeOther)
		return
	}
	y, err := strconv.Atoi(strings.TrimSpace(r.PathValue("year")))
	if err != nil || !timeproj.ValidYearAt(y, s.now()) {
		http.NotFound(w, r)
		return
	}
	title := fmt.Sprintf("Trending in %d — ViewThen", y)
	data, err := s.buildPublicYearData(r, "era", title, y)
	if err != nil {
		s.logger.Error("load era page failed", "year", y, "err", err)
		http.Error(w, "failed to load trending videos", http.StatusInternalServerError)
		return
	}
	s.renderPage(w, "era.html", data, data.IsAuthenticated)
}

func (s *Server) handleSubscriptionsPage(w http.ResponseWriter, r *http.Request) {
	user, ok := auth.UserFromContext(r.Context())
	if !ok {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}

	filter := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("filter")))
	switch filter {
	case "unwatched", "watch-later":
	default:
		filter = "all"
	}

	viewMode := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("view")))
	if viewMode != "grid" {
		viewMode = "list"
	}

	channelFilter := strings.TrimSpace(r.URL.Query().Get("channel"))
	searchQuery := strings.TrimSpace(r.URL.Query().Get("q"))

	loc := timeproj.ParseLocation(user.Timezone)
	now := s.now()
	projected := timeproj.ProjectSchedule(now, loc, user.ReplaySchedule())
	startUTC, endUTC := timeproj.FeedWindowForDate(projected)
	selectedYear := projected.Year

	var subs []store.Channel
	var indexStatus store.IndexingStatus
	var watchLaterCount int
	var feedVideos []store.FeedVideo
	var recs []discovery.Recommendation

	ent := s.userEntitlement(r.Context(), user)

	if s.feedStore != nil {
		var err error
		subs, err = s.feedStore.ListUserSubscriptions(r.Context(), user.ID)
		if err != nil {
			s.logger.Error("load user subscriptions failed", "user_id", user.ID, "err", err)
			http.Error(w, "failed to load subscriptions", http.StatusInternalServerError)
			return
		}
		indexStatus, err = s.feedStore.GetUserIndexingStatus(r.Context(), user.ID)
		if err != nil {
			s.logger.Error("load indexing status failed", "user_id", user.ID, "err", err)
			http.Error(w, "failed to load indexing status", http.StatusInternalServerError)
			return
		}
		watchLaterCount, err = s.feedStore.CountUserWatchLater(r.Context(), user.ID)
		if err != nil {
			s.logger.Error("load watch later count failed", "user_id", user.ID, "err", err)
			http.Error(w, "failed to load watch later count", http.StatusInternalServerError)
			return
		}

		feedVideos, err = s.feedStore.ListUserFeedVideos(r.Context(), store.FeedQuery{
			UserID:      user.ID,
			StartUTC:    startUTC,
			EndUTC:      endUTC,
			ChannelCap:  ent.ChannelCap,
			Filter:      filter,
			ChannelID:   channelFilter,
			SearchQuery: searchQuery,
		})
		if err != nil {
			s.logger.Error("load user feed failed", "user_id", user.ID, "err", err)
			http.Error(w, "failed to load subscription feed", http.StatusInternalServerError)
			return
		}
	}

	if s.discovery != nil && filter != "watch-later" {
		if gotRecs, err := s.discovery.Recommend(r.Context(), user.ID, projected); err == nil {
			recs = gotRecs
		}
	}

	subViews := make([]subChannelView, len(subs))
	activeChannelName := ""
	for i, c := range subs {
		title := c.Title
		if title == "" {
			title = c.ID
		}
		if c.ID == channelFilter {
			activeChannelName = title
		}
		subViews[i] = subChannelView{
			ID:           c.ID,
			Title:        title,
			ThumbnailURL: c.ThumbnailURL,
			IndexStatus:  c.IndexStatus,
			FilterHref:   buildSubsURL(filter, c.ID, searchQuery, viewMode),
			IsActive:     c.ID == channelFilter,
		}
	}
	if channelFilter != "" && activeChannelName == "" {
		activeChannelName = channelFilter
	}

	groups := groupFeedVideos(feedVideos, filter, projected, loc, searchQuery, viewMode)

	discViews := make([]discoveryCardView, len(recs))
	for i, rec := range recs {
		discViews[i] = discoveryCardView{
			VideoID:       rec.VideoID,
			VideoTitle:    rec.VideoTitle,
			ChannelID:     rec.ChannelID,
			ChannelTitle:  rec.ChannelTitle,
			DurationText:  formatDuration(rec.DurationSeconds),
			ViewCountText: formatViews(rec.ViewCount),
			Reason:        rec.Reason,
		}
	}

	pv := s.basePageView(r, "subscriptions", "Subscriptions — ViewThen")
	pv.SelectedYear = selectedYear
	pv.ShowSearch = true
	pv.SearchQuery = searchQuery
	pv.ActiveFilter = filter
	pv.ActiveChannelID = channelFilter
	pv.ViewMode = viewMode
	pv.WatchLaterCount = watchLaterCount
	pv.Subscriptions = subViews
	pv.WatchLaterTabHref = buildSubsURL("watch-later", channelFilter, searchQuery, viewMode)

	canUseDigest := ent.CanUseDigest
	digestStatus := "Off"
	if !canUseDigest {
		digestStatus = ent.PlanLabel
	} else if user.DigestEnabled {
		digestStatus = fmt.Sprintf("Sent at %02d:00", user.DigestHour)
	}

	allReady := indexStatus.Total == 0 || (indexStatus.Ready == indexStatus.Total && indexStatus.Indexing == 0 && indexStatus.Pending == 0 && indexStatus.Failed == 0)
	needsPoll := indexStatus.Indexing > 0 || indexStatus.Pending > 0

	data := subscriptionsData{
		pageView:           pv,
		ProjectedMonthDay:  projected.MonthDayLabel,
		ProjectedDateLabel: projected.DateLabel,
		AllReady:           allReady,
		NeedsPoll:          needsPoll,
		StatusSummary:      indexStatus.Summary,
		ActiveChannelName:  activeChannelName,
		FeedGroups:         groups,
		Discovery:          discViews,
		DigestStatusText:   digestStatus,
		CanUseDigest:       canUseDigest,
		ClearChannelHref:   buildSubsURL(filter, "", searchQuery, viewMode),
		AllTabHref:         buildSubsURL("all", channelFilter, searchQuery, viewMode),
		UnwatchedTabHref:   buildSubsURL("unwatched", channelFilter, searchQuery, viewMode),
		ListViewHref:       buildSubsURL(filter, channelFilter, searchQuery, "list"),
		GridViewHref:       buildSubsURL(filter, channelFilter, searchQuery, "grid"),
	}
	s.renderPage(w, "subscriptions.html", data, true)
}

func (s *Server) handleSettingsPage(w http.ResponseWriter, r *http.Request) {
	user, ok := auth.UserFromContext(r.Context())
	if !ok {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}

	var subs []store.Channel
	if s.feedStore != nil {
		var err error
		subs, err = s.feedStore.ListUserSubscriptions(r.Context(), user.ID)
		if err != nil {
			s.logger.Error("settings load subscriptions failed", "user_id", user.ID, "err", err)
			http.Error(w, "failed to load subscriptions", http.StatusInternalServerError)
			return
		}
	}

	subViews := make([]subChannelView, len(subs))
	for i, c := range subs {
		subViews[i] = subChannelView{
			ID:           c.ID,
			Title:        c.Title,
			ThumbnailURL: c.ThumbnailURL,
			IndexStatus:  c.IndexStatus,
			FilterHref:   buildSubsURL("all", c.ID, "", "list"),
		}
	}

	tzList := make([]string, 0, len(commonTimezones)+1)
	seenTZ := false
	currentTZ := strings.TrimSpace(user.Timezone)
	if currentTZ == "" {
		currentTZ = "UTC"
	}
	for _, tz := range commonTimezones {
		if tz == currentTZ {
			seenTZ = true
		}
		tzList = append(tzList, tz)
	}
	if !seenTZ {
		tzList = append([]string{currentTZ}, tzList...)
	}

	hours := make([]int, 24)
	for i := 0; i < 24; i++ {
		hours[i] = i
	}
	months := make([]monthOption, 12)
	for m := 1; m <= 12; m++ {
		months[m-1] = monthOption{Number: m, Name: time.Month(m).String()}
	}
	days := make([]int, 31)
	for d := 1; d <= 31; d++ {
		days[d-1] = d
	}

	pv := s.basePageView(r, "settings", "Settings — ViewThen")
	selectedYear := int(user.SelectedYear)
	if !timeproj.ValidYear(selectedYear) {
		selectedYear = timeproj.DefaultYear
	}
	pv.SelectedYear = selectedYear
	pv.Subscriptions = subViews
	pv.WatchLaterTabHref = "/subscriptions?filter=watch-later"
	if s.feedStore != nil {
		if count, err := s.feedStore.CountUserWatchLater(r.Context(), user.ID); err == nil {
			pv.WatchLaterCount = count
		}
	}

	loc := timeproj.ParseLocation(currentTZ)
	now := s.now()
	projected := timeproj.ProjectSchedule(now, loc, user.ReplaySchedule())
	localNow := now.In(loc)
	replayDateMode := "realtime"
	startMonth := int(localNow.Month())
	startDay := localNow.Day()
	replayStartLabel := ""
	if user.ReplayStartDate != nil && user.ReplayAnchorDate != nil {
		replayDateMode = "custom"
		startMonth = int(user.ReplayStartDate.Month())
		startDay = user.ReplayStartDate.Day()
		replayStartLabel = user.ReplayStartDate.Format("Jan 2, 2006")
	}

	ent := s.userEntitlement(r.Context(), user)
	var extraHTML template.HTML
	if s.settingsPanel != nil {
		extraHTML = s.settingsPanel(r.Context(), r, user)
	}

	data := settingsData{
		pageView:           pv,
		Saved:              r.URL.Query().Get("saved") == "1",
		ErrorMsg:           strings.TrimSpace(r.URL.Query().Get("error")),
		ReplayDateMode:     replayDateMode,
		ReplayStartMonth:   startMonth,
		ReplayStartDay:     startDay,
		ProjectedDateLabel: projected.DateLabel,
		ReplayStartLabel:   replayStartLabel,
		Months:             months,
		Days:               days,
		Timezones:          tzList,
		CurrentTimezone:    currentTZ,
		DigestEnabled:      user.DigestEnabled,
		DigestHour:         user.DigestHour,
		Hours:              hours,
		CanUseDigest:       ent.CanUseDigest,
		ChannelCap:         ent.ChannelCap,
		RSSDeniedMsg:       ent.RSSDeniedMsg,
		DigestDeniedMsg:    ent.DigestDeniedMsg,
		SettingsExtraHTML:  extraHTML,
	}
	s.renderPage(w, "settings.html", data, true)
}

func (s *Server) populateAuthGuide(ctx context.Context, pv *pageView) {
	if !pv.IsAuthenticated {
		return
	}
	if pv.WatchLaterTabHref == "" {
		pv.WatchLaterTabHref = "/subscriptions?filter=watch-later"
	}
	if s.feedStore == nil {
		return
	}
	if count, err := s.feedStore.CountUserWatchLater(ctx, pv.User.ID); err == nil {
		pv.WatchLaterCount = count
	}
	if subs, err := s.feedStore.ListUserSubscriptions(ctx, pv.User.ID); err == nil {
		subViews := make([]subChannelView, len(subs))
		for i, c := range subs {
			subViews[i] = subChannelView{
				ID:           c.ID,
				Title:        c.Title,
				ThumbnailURL: c.ThumbnailURL,
				IndexStatus:  c.IndexStatus,
				FilterHref:   buildSubsURL("all", c.ID, "", "list"),
			}
		}
		pv.Subscriptions = subViews
	}
}

func (s *Server) handleAboutPage(w http.ResponseWriter, r *http.Request) {
	pv := s.basePageView(r, "about", "About — ViewThen")
	s.populateAuthGuide(r.Context(), &pv)
	s.renderPage(w, "about.html", pv, pv.IsAuthenticated)
}

func (s *Server) handlePrivacyPage(w http.ResponseWriter, r *http.Request) {
	pv := s.basePageView(r, "privacy", "Privacy Policy — ViewThen")
	s.populateAuthGuide(r.Context(), &pv)
	s.renderPage(w, "privacy.html", pv, pv.IsAuthenticated)
}

func (s *Server) handleTermsPage(w http.ResponseWriter, r *http.Request) {
	pv := s.basePageView(r, "terms", "Terms of Service — ViewThen")
	s.populateAuthGuide(r.Context(), &pv)
	s.renderPage(w, "terms.html", pv, pv.IsAuthenticated)
}

// RenderCustomPage renders bodyHTML inside the standard ViewThen layout, including guide and footer hooks.
func (s *Server) RenderCustomPage(w http.ResponseWriter, r *http.Request, page, title string, bodyHTML template.HTML) {
	pv := s.basePageView(r, page, title)
	s.populateAuthGuide(r.Context(), &pv)
	s.renderPage(w, "custom.html", customPageData{
		pageView: pv,
		BodyHTML: bodyHTML,
	}, pv.IsAuthenticated)
}

func (s *Server) handleStaticFile(path, contentType string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		data, err := embeddedAssets.ReadFile(path)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", contentType)
		w.Header().Set("Cache-Control", "public, max-age=3600")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(data)
	}
}

func groupFeedVideos(videos []store.FeedVideo, filter string, projected timeproj.ProjectedDate, loc *time.Location, searchQuery, viewMode string) []feedGroupView {
	if len(videos) == 0 {
		return nil
	}
	if filter == "watch-later" {
		return []feedGroupView{{
			Label:  "Watch Later",
			Videos: toVideoCardsWithFilter(videos, filter, searchQuery, viewMode, loc),
		}}
	}

	var groups []feedGroupView
	idxByKey := make(map[string]int, 3)

	for _, v := range videos {
		bucket := timeproj.BucketForProjectedDate(v.PublishedAt, projected, loc)
		card := toVideoCard(v, buildSubsURL(filter, v.ChannelID, searchQuery, viewMode), loc)
		if idx, ok := idxByKey[bucket.Key]; ok {
			groups[idx].Videos = append(groups[idx].Videos, card)
		} else {
			idxByKey[bucket.Key] = len(groups)
			groups = append(groups, feedGroupView{
				Label:  bucket.Label,
				Videos: []videoCardView{card},
			})
		}
	}
	return groups
}

func toVideoCards(videos []store.FeedVideo, channelHref string, loc *time.Location) []videoCardView {
	out := make([]videoCardView, len(videos))
	for i, v := range videos {
		out[i] = toVideoCard(v, channelHref, loc)
	}
	return out
}

func toVideoCardsWithFilter(videos []store.FeedVideo, filter, searchQuery, viewMode string, loc *time.Location) []videoCardView {
	out := make([]videoCardView, len(videos))
	for i, v := range videos {
		out[i] = toVideoCard(v, buildSubsURL(filter, v.ChannelID, searchQuery, viewMode), loc)
	}
	return out
}

func toVideoCard(v store.FeedVideo, channelHref string, loc *time.Location) videoCardView {
	if loc == nil {
		loc = time.UTC
	}
	chTitle := v.ChannelTitle
	if chTitle == "" {
		chTitle = v.ChannelID
	}
	return videoCardView{
		ID:                  v.ID,
		Title:               v.Title,
		ChannelID:           v.ChannelID,
		ChannelTitle:        chTitle,
		ChannelThumbnailURL: v.ChannelThumbnailURL,
		ChannelFilterHref:   channelHref,
		DurationText:        formatDuration(v.DurationSeconds),
		ViewCountText:       formatViews(v.ViewCount),
		PublishedText:       v.PublishedAt.In(loc).Format("Jan 2, 2006"),
		Watched:             v.Watched,
		InWatchLater:        v.InWatchLater,
	}
}

func toActiveChannels(channels []store.YearChannel, year int) []popularChannelView {
	out := make([]popularChannelView, len(channels))
	for i, c := range channels {
		title := c.Title
		if title == "" {
			title = c.ID
		}
		meta := ""
		if c.VideoCount == 1 {
			meta = fmt.Sprintf("1 video in %d", year)
		} else if c.VideoCount > 1 {
			meta = fmt.Sprintf("%d videos in %d", c.VideoCount, year)
		}
		out[i] = popularChannelView{
			ID:           c.ID,
			Title:        title,
			ThumbnailURL: c.ThumbnailURL,
			MetaText:     meta,
		}
	}
	return out
}

func buildSubsURL(filter, channelID, searchQuery, viewMode string) string {
	q := url.Values{}
	if filter != "" && filter != "all" {
		q.Set("filter", filter)
	}
	if channelID != "" {
		q.Set("channel", channelID)
	}
	if searchQuery != "" {
		q.Set("q", searchQuery)
	}
	if viewMode == "grid" {
		q.Set("view", "grid")
	}
	encoded := q.Encode()
	if encoded == "" {
		return "/subscriptions"
	}
	return "/subscriptions?" + encoded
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

func formatViews(views int64) string {
	if views <= 0 {
		return ""
	}
	return formatCompactCount(views) + " views"
}

func formatCompactCount(n int64) string {
	switch {
	case n >= 1_000_000_000:
		return fmt.Sprintf("%.1fB", float64(n)/1_000_000_000)
	case n >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(n)/1_000_000)
	case n >= 1_000:
		return fmt.Sprintf("%.1fK", float64(n)/1_000)
	default:
		return strconv.FormatInt(n, 10)
	}
}

// Unused import guard for html/template if templates are initialized in assets.go.
var _ = (*template.Template)(nil)
