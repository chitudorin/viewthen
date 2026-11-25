package indexer

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/chitudorin/viewthen/internal/store"
	"github.com/chitudorin/viewthen/internal/timeproj"
)

const prewarmSeedPriority int16 = 2

// SeedChannel identifies a curated classic 2009–2016 public YouTube channel.
type SeedChannel struct {
	ID    string
	Label string
}

var curatedSeeds = []SeedChannel{
	{ID: "UCsooa4yRKGN_zEE8iknghZA", Label: "TED-Ed"},
	{ID: "UC6nSFpj9HTCZ5t-N3Rm3-HA", Label: "Vsauce"},
	{ID: "UCHnyfMqiRRG1u-2MsSQLbXA", Label: "Veritasium"},
	{ID: "UC2C_jShtL725hvbm1arSV9w", Label: "CGP Grey"},
	{ID: "UC9-y-6csu5WGm29I7JiwpnA", Label: "Computerphile"},
	{ID: "UCoxcjq-8xIDTYp3uz647V5A", Label: "Numberphile"},
	{ID: "UCZYTClx2T1of7BRZ86-8fow", Label: "SciShow"},
	{ID: "UCX6b17PVsYBQ0ip5gyeme-Q", Label: "CrashCourse"},
	{ID: "UCUHW94eEFW7hkUMVaZz4eDg", Label: "minutephysics"},
	{ID: "UCvjgXvBlbQiydffZU7m1_aw", Label: "The Coding Train"},
	{ID: "UCYO_jab_esuFRV4b17AJtAw", Label: "3Blue1Brown"},
	{ID: "UCBa659QWEk1AI4Tg--mrJ2A", Label: "Tom Scott"},
	{ID: "UCsXVk37bltHxD1rDPwtNM8Q", Label: "Kurzgesagt"},
	{ID: "UC4a-Gbdw7vOaccHmFo40b9g", Label: "Khan Academy"},
	{ID: "UC7_gcs09iThXybpVgjHZ_7g", Label: "PBS Space Time"},
	{ID: "UCJ0-OtVpF0wOKEqT2Z1HEtA", Label: "ElectroBOOM"},
	{ID: "UC6107grRI4m0o2-emgoDnAA", Label: "SmarterEveryDay"},
	{ID: "UCY1kMZp36IQSyNx_9h4mpCg", Label: "Mark Rober"},
	{ID: "UCBJycsmduvYEL83R_U4JriQ", Label: "Marques Brownlee"},
	{ID: "UCXuqSBlHAE6Xw-yeJA0Tunw", Label: "Linus Tech Tips"},
	{ID: "UCH4BNI0-FOK2dMXoFtViWHw", Label: "Be Smart"},
	{ID: "UCq6VFHwMzcMXbuKyG7SQYIg", Label: "penguinz0"},
	{ID: "UC-lHJZR3Gqxm24_Vd_AJ5Yw", Label: "PewDiePie"},
	{ID: "UCqmugCqELzhIMNYnsjScXXw", Label: "Vsauce2"},
	{ID: "UCwmFOfFuvRPI112vR5DNnrA", Label: "Vsauce3"},
	{ID: "UCC552Sd-3nyi_tk2BudLUzA", Label: "AsapSCIENCE"},
	{ID: "UCeiYXex_fwgYDonaTcSIk6w", Label: "MinuteEarth"},
	{ID: "UCvBqzzvUBLCs8Y7Axb-jZew", Label: "Sixty Symbols"},
	{ID: "UCtESv1e7ntJaLJYKIO1FoYw", Label: "Periodic Videos"},
	{ID: "UCxzC4EngIsMrPmbm6Nxvb-A", Label: "Scott Manley"},
	{ID: "UCGaVdbSav8xWuFWTadK6loA", Label: "vlogbrothers"},
	{ID: "UCSAUGyc_xA8uYzaIVG6MESQ", Label: "nigahiga"},
	{ID: "UC4PooiX37Pld1T8J5SYT-SQ", Label: "Good Mythical Morning"},
	{ID: "UCtinbF-Q-fVthA0qrFQTgXQ", Label: "CaseyNeistat"},
	{ID: "UCUK0HBIBWgM2c4vsPhkYY4w", Label: "The Slow Mo Guys"},
	{ID: "UCY30JRSgfhYXA6i6xX1erWg", Label: "Smosh"},
	{ID: "UClFSU9_bUb4Rc6OYfTt5SPw", Label: "Philip DeFranco"},
	{ID: "UCPcFg7aBbaVzXoIKSNqwaww", Label: "jacksfilms"},
	{ID: "UCsn6cjffsvyOZCZxvGoJxGg", Label: "Corridor Digital"},
	{ID: "UCRijo3ddMTht_IHyNSNXpNQ", Label: "Dude Perfect"},
	{ID: "UCJkMlOu7faDgqh4PfzbpLdg", Label: "Nerdwriter1"},
	{ID: "UCXGgrKt94gR6lmN4aN3mYTg", Label: "Austin Evans"},
	{ID: "UCiDJtJKMICpb9B1qf7qjEOA", Label: "Adam Savage's Tested"},
	{ID: "UCsTcErHg8oDvUnTzoqsYeNw", Label: "Unbox Therapy"},
	{ID: "UCRIZtPl9nb9RiXc9btSTQNw", Label: "Food Wishes"},
	{ID: "UCyC_4jvPzLiSkJkLIkA7B8g", Label: "Lindsey Stirling"},
	{ID: "UC7_YxT-KID8kRbqZo7MyscQ", Label: "Markiplier"},
	{ID: "UCYzPXprvl5Y-Sf0g4vX-m6g", Label: "jacksepticeye"},
	{ID: "UCsvn_Po0SmunchJYOWpOxMg", Label: "videogamedunkey"},
	{ID: "UCshoKvlZGZ20rVgazZp5vnQ", Label: "CaptainSparklez"},
}

// CuratedSeeds returns a copy of the curated 2009–2016 seed channel list.
func CuratedSeeds() []SeedChannel {
	out := make([]SeedChannel, len(curatedSeeds))
	copy(out, curatedSeeds)
	return out
}

// PrewarmStore defines the store operations required to seed curated channels.
type PrewarmStore interface {
	QuotaStore
	GetChannel(ctx context.Context, id string) (store.Channel, error)
	UpsertChannel(ctx context.Context, c store.Channel) (store.Channel, error)
	EnqueueIndexJob(ctx context.Context, channelID, jobType string, priority, targetYear int16) (store.IndexJob, error)
}

// PrewarmConfig configures a Prewarmer.
type PrewarmConfig struct {
	Store           PrewarmStore
	YouTube         YouTubeClient
	DailyQuotaLimit int
	Seeds           []SeedChannel
	Now             func() time.Time
}

// PrewarmOptions controls a single Prewarmer.Run invocation.
type PrewarmOptions struct {
	Limit  int
	DryRun bool
}

// PrewarmResult summarizes a Prewarmer.Run execution.
type PrewarmResult struct {
	SelectedSeeds []SeedChannel
	SeededCount   int
	EnqueuedCount int
	DryRun        bool
}

// Prewarmer seeds curated 2009–2016 public YouTube channels into the database
// and queues background backfill jobs using the official YouTube client and quota guard.
type Prewarmer struct {
	store PrewarmStore
	yt    YouTubeClient
	quota *QuotaGuard
	seeds []SeedChannel
	now   func() time.Time
}

// NewPrewarmer constructs a Prewarmer with safe defaults.
func NewPrewarmer(cfg PrewarmConfig) *Prewarmer {
	dailyLimit := cfg.DailyQuotaLimit
	if dailyLimit <= 0 {
		dailyLimit = defaultDailyQuotaLimit
	}
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	seeds := cfg.Seeds
	if len(seeds) == 0 {
		seeds = CuratedSeeds()
	} else {
		copied := make([]SeedChannel, len(seeds))
		copy(copied, seeds)
		seeds = copied
	}

	var quota *QuotaGuard
	if cfg.Store != nil {
		quota = NewQuotaGuard(cfg.Store, dailyLimit, nowFn)
	}

	return &Prewarmer{
		store: cfg.Store,
		yt:    cfg.YouTube,
		quota: quota,
		seeds: seeds,
		now:   nowFn,
	}
}

// Run selects up to opts.Limit curated channels and, unless opts.DryRun is true,
// fetches their metadata via channels.list under the quota guard, marks them as
// is_curated_seed = true, and enqueues priority-2 backfill jobs.
func (p *Prewarmer) Run(ctx context.Context, opts PrewarmOptions) (PrewarmResult, error) {
	if opts.Limit < 0 {
		return PrewarmResult{}, fmt.Errorf("prewarm: limit must be non-negative, got %d", opts.Limit)
	}

	selected := make([]SeedChannel, len(p.seeds))
	copy(selected, p.seeds)
	if opts.Limit > 0 && opts.Limit < len(selected) {
		selected = selected[:opts.Limit]
	}

	res := PrewarmResult{
		SelectedSeeds: selected,
		DryRun:        opts.DryRun,
	}
	if opts.DryRun || len(selected) == 0 {
		return res, nil
	}
	if p.store == nil || p.quota == nil {
		return res, errors.New("prewarm: store is required")
	}
	if p.yt == nil {
		return res, errors.New("prewarm: youtube client is required")
	}

	ids := make([]string, 0, len(selected))
	for _, s := range selected {
		if id := strings.TrimSpace(s.ID); id != "" {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return res, nil
	}

	// Reserve 1 quota unit per channels.list batch (up to 50 IDs per request).
	batches := (len(ids) + refreshBatchSize - 1) / refreshBatchSize
	if err := p.quota.Reserve(ctx, batches); err != nil {
		return res, err
	}

	ytChannels, err := p.yt.ListChannels(ctx, ids)
	if err != nil {
		if isYouTubeQuotaError(err) {
			return res, ErrQuotaExhausted
		}
		return res, err
	}

	now := p.now().UTC()
	targetYear := int16(timeproj.MaxYearFor(now))
	for _, ytCh := range ytChannels {
		existing, err := p.store.GetChannel(ctx, ytCh.ID)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return res, err
		}

		var pubPtr *time.Time
		if !ytCh.PublishedAt.IsZero() {
			t := ytCh.PublishedAt.UTC()
			pubPtr = &t
		} else {
			pubPtr = existing.PublishedAt
		}
		topics := ytCh.TopicCategories
		if topics == nil {
			topics = []string{}
		}

		indexStatus := existing.IndexStatus
		if indexStatus == "" {
			indexStatus = "pending"
		}

		if _, err := p.store.UpsertChannel(ctx, store.Channel{
			ID:                  ytCh.ID,
			Title:               ytCh.Title,
			UploadsPlaylistID:   ytCh.UploadsPlaylistID,
			ThumbnailURL:        ytCh.ThumbnailURL,
			Country:             ytCh.Country,
			DefaultLanguage:     ytCh.DefaultLanguage,
			TopicCategories:     topics,
			PublishedAt:         pubPtr,
			VideoCount:          ytCh.VideoCount,
			SubscriberCount:     ytCh.SubscriberCount,
			IsCuratedSeed:       true,
			IndexStatus:         indexStatus,
			NextPageToken:       existing.NextPageToken,
			PagesFetched:        existing.PagesFetched,
			LastIndexedAt:       existing.LastIndexedAt,
			MetadataRefreshedAt: &now,
			LastError:           existing.LastError,
		}); err != nil {
			return res, err
		}
		res.SeededCount++

		if indexStatus == "pending" || indexStatus == "indexing" {
			if _, err := p.store.EnqueueIndexJob(ctx, ytCh.ID, "backfill", prewarmSeedPriority, targetYear); err != nil {
				return res, err
			}
			res.EnqueuedCount++
		}
	}

	return res, nil
}
