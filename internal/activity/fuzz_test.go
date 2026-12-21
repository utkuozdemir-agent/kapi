package activity_test

import (
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/utkuozdemir/kapi/internal/activity"
)

func FuzzActivityStoreQuery(f *testing.F) {
	store := activity.NewStore(50, func() time.Time {
		return time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	})
	defer func() { _ = store.Close() }()

	f.Add("alice", "cli", "m1", "/v1/chat/completions", "auto_reserve", uint8(0), uint8(0), int64(200))
	f.Add("'; DROP TABLE request_events;--", "x\x00y", "模型", "/v1/rerank", "a'b\"c", uint8(1), uint8(2), int64(503))
	f.Add("", "", "", "", "", uint8(3), uint8(1), int64(0))

	results := []activity.ResultFilter{
		activity.ResultAll,
		activity.ResultOK,
		activity.ResultDenied,
		activity.ResultError,
	}
	sorts := []activity.SortOrder{
		activity.SortNewest,
		activity.SortOldest,
		activity.SortDurationDesc,
	}

	f.Fuzz(func(_ *testing.T, user, client, model, endpoint, reason string, resIdx, sortIdx uint8, status int64) {
		rec := store.Record(activity.Record{
			UserID:   user,
			UserName: user,
			ClientID: client,
			Model:    model,
			Endpoint: endpoint,
			Reason:   reason,
			Status:   int(status % 600),
			Denied:   resIdx%2 == 1,
		})

		_ = store.Query(activity.Query{
			User:     user,
			Client:   client,
			Model:    model,
			Endpoint: endpoint,
			Reason:   reason,
			Result:   results[int(resIdx)%len(results)],
			Sort:     sorts[int(sortIdx)%len(sorts)],
			Before:   rec.ID + 1,
			Limit:    10,
		})
	})
}

func FuzzActivityUsageQuery(f *testing.F) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	store := activity.NewStore(60, func() time.Time { return now })
	defer func() { _ = store.Close() }()

	f.Add("alice", "m1", int64(1000), int64(500), int64(100), float64(1.5), uint8(0))
	f.Add("'; DROP TABLE request_events;--", "img", int64(-10), int64(99999), int64(0), float64(0), uint8(2))
	f.Add("", "", int64(0), int64(0), int64(50), math.NaN(), uint8(3))

	groups := []activity.UsageGroupBy{
		activity.GroupByUser,
		activity.GroupByModel,
		activity.GroupByClient,
		activity.GroupByKind,
		activity.GroupByEndpoint,
	}

	states := []string{"", "loaded", "loading", "unloaded"}

	f.Fuzz(func(t *testing.T, user, model string, inTok, cacheTok, outTok int64, decodeSec float64, groupIdx uint8) {
		stream := groupIdx%2 == 0
		store.Record(activity.Record{
			At:              now.Add(-time.Hour),
			UserID:          user,
			UserName:        user,
			ClientID:        "cli",
			Model:           model,
			Endpoint:        "/v1/chat/completions",
			Stream:          stream,
			Status:          200,
			RuntimeState:    states[int(groupIdx)%len(states)],
			Duration:        time.Second,
			TTFT:            100 * time.Millisecond,
			DecodeSeconds:   decodeSec,
			InputTokens:     inTok,
			CacheReadTokens: cacheTok,
			OutputTokens:    outTok,
		})

		rep := store.Usage(activity.UsageQuery{
			Since:           now.Add(-24 * time.Hour),
			Until:           now,
			GroupBy:         groups[int(groupIdx)%len(groups)],
			TZOffsetMinutes: (int(groupIdx) % 27 * 60) - 720,
		})

		require.False(t, math.IsNaN(rep.Summary.CacheHitRate) || math.IsInf(rep.Summary.CacheHitRate, 0))
		require.GreaterOrEqual(t, rep.Summary.CacheHitRate, 0.0)
		require.LessOrEqual(t, rep.Summary.CacheHitRate, 1.0)
		require.False(t, math.IsNaN(rep.Summary.AvgDecodeTPS) || math.IsInf(rep.Summary.AvgDecodeTPS, 0))
		require.Len(t, rep.Heatmap, 168)

		n := len(rep.Timeseries.Timestamps)
		require.Len(t, rep.Timeseries.BucketInputTokens, n)
		require.Len(t, rep.Timeseries.BucketCacheReadTokens, n)
		require.Len(t, rep.Timeseries.BucketDenied, n)
		require.Len(t, rep.Timeseries.BucketErrors, n)
		require.Len(t, rep.Timeseries.BucketActiveSeconds, n)
		require.Len(t, rep.Timeseries.BucketTTFTP50Ms, n)
		require.Len(t, rep.Timeseries.BucketDecodeTPS, n)
		for _, s := range rep.Timeseries.Series {
			require.Len(t, s.Tokens, n)
			require.Len(t, s.Requests, n)
		}
	})
}
