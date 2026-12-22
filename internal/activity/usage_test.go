package activity_test

import (
	"fmt"
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/utkuozdemir/kapi/internal/activity"
)

func TestStoreUsageAggregationPercentilesAndDeltas(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	store := activity.NewStore(200, func() time.Time { return now })
	defer func() { _ = store.Close() }()

	// Older anchor event so OldestAt covers the full prior window [-48h, -24h).
	store.Record(activity.Record{
		At:              now.Add(-49 * time.Hour),
		UserID:          "alice",
		UserName:        "Alice",
		ClientID:        "alice_cli",
		Model:           "m1",
		Kind:            activity.KindChat,
		Status:          200,
		Duration:        4 * time.Second,
		InputTokens:     500,
		CacheReadTokens: 100,
		OutputTokens:    100,
	})
	store.Record(activity.Record{
		At:              now.Add(-36 * time.Hour),
		UserID:          "alice",
		UserName:        "Alice",
		ClientID:        "alice_cli",
		Model:           "m1",
		Kind:            activity.KindChat,
		Status:          200,
		Duration:        4 * time.Second,
		InputTokens:     500,
		CacheReadTokens: 100,
		OutputTokens:    100,
	})

	// Current 24h window: 5 streaming samples for exact TTFT p50/p95.
	ttfts := []time.Duration{
		100 * time.Millisecond,
		200 * time.Millisecond,
		300 * time.Millisecond,
		400 * time.Millisecond,
		500 * time.Millisecond,
	}
	for i, ttft := range ttfts {
		store.Record(activity.Record{
			At:              now.Add(-time.Duration(i+1) * time.Hour),
			UserID:          "alice",
			UserName:        "Alice",
			ClientID:        "alice_cli",
			Model:           "m1",
			Kind:            activity.KindChat,
			Stream:          true,
			Status:          200,
			Duration:        2 * time.Second,
			TTFT:            ttft,
			DecodeSeconds:   1.0,
			HasUsage:        true,
			InputTokens:     1000,
			CacheReadTokens: 800,
			OutputTokens:    50,
		})
	}

	// Non-chat workload + denial.
	store.Record(activity.Record{
		At:       now.Add(-2 * time.Hour),
		UserID:   "bob",
		UserName: "Bob",
		ClientID: "bob_cli",
		Model:    "img-1",
		Kind:     activity.KindImage,
		Status:   200,
		Duration: 10 * time.Second,
	})
	store.Record(activity.Record{
		At:       now.Add(-1 * time.Hour),
		UserID:   "bob",
		UserName: "Bob",
		ClientID: "bob_cli",
		Model:    "m1",
		Kind:     activity.KindChat,
		Status:   503,
		Denied:   true,
		Reason:   "exclusive",
	})

	report := store.Usage(activity.UsageQuery{
		Since:   now.Add(-24 * time.Hour),
		Until:   now,
		GroupBy: activity.GroupByUser,
	})

	require.Equal(t, time.Hour, report.Bucket)
	require.Equal(t, int64(6), report.Summary.Requests)
	require.Equal(t, int64(1), report.Summary.Denied)
	require.Equal(t, int64(5000), report.Summary.InputTokens)
	require.Equal(t, int64(4000), report.Summary.CacheReadTokens)
	require.Equal(t, int64(250), report.Summary.OutputTokens)
	require.Equal(t, int64(5250), report.Summary.TotalTokens)
	require.InDelta(t, 0.8, report.Summary.CacheHitRate, 0.001)
	require.InDelta(t, 20.0, report.Summary.ActiveSeconds, 0.001)
	require.InDelta(t, 50.0, report.Summary.AvgDecodeTPS, 0.001)
	require.InDelta(t, 300.0, report.Summary.TTFTP50Ms, 0.001)
	require.InDelta(t, 480.0, report.Summary.TTFTP95Ms, 0.001)
	require.Equal(t, int64(1), report.Summary.PrevRequests)
	require.Equal(t, int64(600), report.Summary.PrevTotalTokens)
	require.Len(t, report.Users, 2)
	require.Equal(t, "alice", report.Users[0].UserID)
	require.InDelta(t, 0.5, report.Users[0].ActiveShare, 0.001)
	require.Equal(t, "m1", report.Users[0].FavoriteModel)
	require.Len(t, report.Models, 2)
	require.Len(t, report.Denials, 1)
	require.Equal(t, "exclusive", report.Denials[0].Reason)
	require.InDelta(t, 1.0, report.Denials[0].Share, 0.001)

	// Verify gap-filled timeseries lengths match.
	n := len(report.Timeseries.Timestamps)
	require.Equal(t, 25, n)
	require.Len(t, report.Timeseries.BucketInputTokens, n)
	require.Len(t, report.Timeseries.BucketCacheReadTokens, n)
	require.Len(t, report.Timeseries.Series, 2)
	for _, s := range report.Timeseries.Series {
		require.Len(t, s.Tokens, n)
		require.Len(t, s.Requests, n)
	}
}

func TestStoreUsageTopEightOtherRollup(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	store := activity.NewStore(100, func() time.Time { return now })
	defer func() { _ = store.Close() }()

	for i := range 10 {
		store.Record(activity.Record{
			At:           now.Add(-time.Hour),
			UserID:       fmt.Sprintf("u%02d", i),
			UserName:     fmt.Sprintf("User %d", i),
			Model:        "m1",
			Status:       200,
			InputTokens:  int64((i + 1) * 100),
			OutputTokens: 10,
		})
	}

	report := store.Usage(activity.UsageQuery{
		Since:   now.Add(-6 * time.Hour),
		Until:   now,
		GroupBy: activity.GroupByUser,
	})
	require.Len(t, report.Timeseries.Series, 9) // top 8 + Other
	require.Equal(t, "other", report.Timeseries.Series[8].Key)
	require.Equal(t, "Other", report.Timeseries.Series[8].Label)
	require.False(t, math.IsNaN(report.Summary.CacheHitRate))
}

func TestStoreUsageModelFilter(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	store := activity.NewStore(100, func() time.Time { return now })
	t.Cleanup(func() { _ = store.Close() })

	store.Record(activity.Record{
		At:           now.Add(-2 * time.Hour),
		UserID:       "alice",
		UserName:     "Alice",
		Model:        "admin_only",
		Kind:         activity.KindChat,
		Status:       200,
		InputTokens:  500,
		OutputTokens: 100,
		Duration:     5 * time.Second,
	})
	store.Record(activity.Record{
		At:           now.Add(-1 * time.Hour),
		UserID:       "bob",
		UserName:     "Bob",
		Model:        "public_model",
		Kind:         activity.KindChat,
		Status:       200,
		InputTokens:  50,
		OutputTokens: 10,
		Duration:     time.Second,
	})

	report := store.Usage(activity.UsageQuery{
		Since:       now.Add(-6 * time.Hour),
		Until:       now,
		GroupBy:     activity.GroupByUser,
		ModelFilter: func(m string) bool { return m == "public_model" },
	})
	require.Equal(t, int64(1), report.Summary.Requests)
	require.Equal(t, int64(60), report.Summary.TotalTokens)
	require.Equal(t, 1, report.Summary.ActiveModels)
	require.Equal(t, 1, report.Summary.ActiveUsers)
	require.Len(t, report.Models, 1)
	require.Equal(t, "public_model", report.Models[0].Model)
	require.Len(t, report.Users, 1)
	require.Equal(t, "bob", report.Users[0].UserID)
}

func TestUsageShowsLatestUserName(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	s := activity.NewStore(100, func() time.Time { return now })
	defer s.Close()
	s.Record(activity.Record{At: now.Add(-2 * time.Hour), UserID: "bob_1", UserName: "bob", Status: 200})
	s.Record(activity.Record{At: now.Add(-time.Hour), UserID: "bob_1", UserName: "Robert", Status: 200})
	u := s.Usage(activity.UsageQuery{Until: now})
	require.Equal(t, "Robert", u.Users[0].UserName)
}

func TestUsageActiveSecondsExcludeQueue(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	s := activity.NewStore(100, func() time.Time { return now })
	defer s.Close()
	s.Record(
		activity.Record{
			At:            now.Add(-time.Hour),
			UserID:        "bob",
			Status:        200,
			Duration:      240 * time.Second,
			LeaseDuration: 2 * time.Second,
		},
	)
	b, err := s.LoadActiveTimeBuckets(t.Context(), now.Add(-3*time.Hour))
	require.NoError(t, err)
	require.Equal(t, 2*time.Second, time.Duration(b[0].DurationNs), "budget")
	u := s.Usage(activity.UsageQuery{Until: now})
	require.InDelta(t, 2, u.Summary.ActiveSeconds, 0.001, "usage")
}

func TestUsageDayBucketsStartAtLocalMidnight(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	s := activity.NewStore(100, func() time.Time { return now })
	defer s.Close()
	u := s.Usage(activity.UsageQuery{Until: now, Since: now.Add(-30 * 24 * time.Hour), TZOffsetMinutes: -480})
	local := u.Timeseries.Timestamps[1].In(time.FixedZone("PST", -8*3600))
	require.Equal(t, 0, local.Hour(), "day bucket starts at %s local", local)
}
