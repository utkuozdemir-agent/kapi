package demo_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/utkuozdemir/kapi/internal/activity"
	"github.com/utkuozdemir/kapi/internal/demo"
	"github.com/utkuozdemir/kapi/internal/policy"
)

func TestDemoModeSeedsRichValidData(t *testing.T) {
	mocks := demo.StartMockUpstreams()
	defer mocks.Close()

	cfg := demo.BuildConfig(":18080", ":19090", mocks)
	require.NoError(t, cfg.Validate())
	require.Positive(t, cfg.Upstream.QueueTimeout)

	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	eng, err := policy.New(cfg, "", func() time.Time { return now })
	require.NoError(t, err)

	store, err := activity.Open(
		activity.Options{Path: ":memory:", Capacity: 2000, Now: func() time.Time { return now }},
	)
	require.NoError(t, err)
	defer func() { _ = store.Close() }()

	demo.Seed(store, eng, now)
	require.Equal(t, 1500, store.Count())

	rep := store.Usage(
		activity.UsageQuery{Since: now.Add(-30 * 24 * time.Hour), Until: now, GroupBy: activity.GroupByUser},
	)
	require.Greater(t, rep.Summary.Requests, int64(1300))
	require.Greater(t, rep.Summary.Denied, int64(20))
	require.Len(t, rep.Users, 5)
	require.Len(t, rep.Models, 8)
	require.Len(t, rep.Kinds, 6)
	require.Greater(t, rep.Summary.CacheHitRate, 0.3)
	require.Greater(t, rep.Summary.AvgDecodeTPS, 20.0)
}
