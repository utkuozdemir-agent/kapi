package activity_test

import (
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/utkuozdemir/kapi/internal/activity"
	"github.com/utkuozdemir/kapi/internal/usage"
)

func TestStoreRingWrapOrderAndLookup(t *testing.T) {
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	store := activity.NewStore(3, func() time.Time { return now })

	require.Equal(t, 3, store.Capacity())
	require.Equal(t, 0, store.Count())
	require.Empty(t, store.Recent())

	ids := make([]uint64, 0, 5)
	for i := range 5 {
		rec := store.Record(activity.Record{
			UserID:   fmt.Sprintf("u%d", i),
			Model:    "m1",
			Status:   200,
			Upstream: "default",
		})
		ids = append(ids, rec.ID)
		require.Equal(t, uint64(i+1), rec.ID)
		require.Equal(t, now, rec.At)
	}

	require.Equal(t, 3, store.Count())

	recent := store.Recent()
	require.Len(t, recent, 3)
	require.Equal(t, uint64(5), recent[0].ID)
	require.Equal(t, uint64(4), recent[1].ID)
	require.Equal(t, uint64(3), recent[2].ID)

	_, ok := store.Get(ids[0])
	require.False(t, ok)
	_, ok = store.Get(ids[1])
	require.False(t, ok)
	_, ok = store.Get(0)
	require.False(t, ok)

	got, ok := store.Get(ids[3])
	require.True(t, ok)
	require.Equal(t, "u3", got.UserID)
}

func TestKindForEndpoint(t *testing.T) {
	require.Equal(t, activity.KindEmbedding, activity.KindForEndpoint(usage.EndpointEmbeddings))
	require.Equal(t, activity.KindChat, activity.KindForEndpoint(usage.EndpointChatCompletions))
	require.Equal(t, activity.KindChat, activity.KindForEndpoint(usage.EndpointResponses))
	require.Equal(t, activity.KindChat, activity.KindForEndpoint(usage.EndpointCompletions))
	require.Equal(t, activity.KindChat, activity.KindForEndpoint(usage.EndpointMessages))
}

func TestStoreConcurrentAccess(t *testing.T) {
	store := activity.NewStore(16, time.Now)

	var wg sync.WaitGroup
	for g := range 8 {
		wg.Go(func() {
			for i := range 50 {
				rec := store.Record(activity.Record{
					UserID: fmt.Sprintf("u%d", g),
					Model:  fmt.Sprintf("m%d", i%3),
					Status: 200,
				})
				_, _ = store.Get(rec.ID)
				_ = store.Recent()
			}
		})
	}

	wg.Wait()
	require.Equal(t, 16, store.Count())
}

func TestStoreQueryFiltersSortAndCursors(t *testing.T) {
	base := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	store := activity.NewStore(10, func() time.Time { return base })

	empty := store.Query(activity.Query{})
	require.Equal(t, 0, empty.Total)
	require.Equal(t, 10, empty.Capacity)
	require.True(t, empty.OldestAt.IsZero())
	require.Empty(t, empty.Events)

	store.Record(activity.Record{
		At: base, UserID: "alice", ClientID: "alice_cli", Model: "m1",
		Endpoint: "/v1/chat/completions", Kind: activity.KindChat, Status: 200, Duration: 2 * time.Second,
	})
	store.Record(activity.Record{
		At: base.Add(time.Minute), UserID: "bob", ClientID: "bob_cli", Model: "m2",
		Endpoint: "/v1/embeddings", Kind: activity.KindEmbedding, Status: 200, Duration: 100 * time.Millisecond,
	})
	store.Record(activity.Record{
		At: base.Add(2 * time.Minute), UserID: "bob", ClientID: "bob_cli", Model: "m1",
		Endpoint: "/v1/chat/completions", Kind: activity.KindChat, Status: 503, Denied: true, Reason: "reservation",
	})
	store.Record(activity.Record{
		At: base.Add(3 * time.Minute), UserID: "alice", ClientID: "alice_cli", Model: "m1",
		Endpoint: "/v1/chat/completions", Kind: activity.KindChat, Status: 502, Reason: "upstream_error",
		Duration: 5 * time.Second,
	})

	// All metadata and newest-first default.
	p := store.Query(activity.Query{Limit: 2})
	require.Equal(t, 4, p.Total)
	require.Equal(t, 1, p.Denied)
	require.Equal(t, 4, p.Matched)
	require.Equal(t, base, p.OldestAt)
	require.Len(t, p.Events, 2)
	require.Equal(t, uint64(4), p.Events[0].ID)
	require.Equal(t, uint64(3), p.Events[1].ID)
	require.Equal(t, uint64(3), p.NextBefore)

	// Cursor pagination via before.
	p2 := store.Query(activity.Query{Before: p.NextBefore, Limit: 2})
	require.Len(t, p2.Events, 2)
	require.Equal(t, uint64(2), p2.Events[0].ID)
	require.Equal(t, uint64(1), p2.Events[1].ID)
	require.Equal(t, uint64(0), p2.NextBefore)

	// Live tail cursor via after.
	tail := store.Query(activity.Query{After: 2})
	require.Len(t, tail.Events, 2)
	require.Equal(t, uint64(4), tail.Events[0].ID)
	require.Equal(t, uint64(3), tail.Events[1].ID)

	// Sort oldest and duration_desc.
	oldest := store.Query(activity.Query{Sort: activity.SortOldest})
	require.Equal(t, uint64(1), oldest.Events[0].ID)
	byDur := store.Query(activity.Query{Sort: activity.SortDurationDesc})
	require.Equal(t, uint64(4), byDur.Events[0].ID)
	require.Equal(t, uint64(1), byDur.Events[1].ID)

	// Filters.
	require.Equal(t, 2, store.Query(activity.Query{User: "alice"}).Matched)
	require.Equal(t, 1, store.Query(activity.Query{Client: "bob_cli", Kind: activity.KindEmbedding}).Matched)
	require.Equal(t, 1, store.Query(activity.Query{Model: "m2", Endpoint: "/v1/embeddings"}).Matched)
	require.Equal(t, 2, store.Query(activity.Query{Result: activity.ResultOK}).Matched)
	require.Equal(t, 1, store.Query(activity.Query{Result: activity.ResultDenied, Reason: "reservation"}).Matched)
	require.Equal(t, 1, store.Query(activity.Query{Result: activity.ResultError, Reason: "upstream_error"}).Matched)
	require.Equal(
		t,
		2,
		store.Query(activity.Query{Since: base.Add(time.Minute), Until: base.Add(2 * time.Minute)}).Matched,
	)
}
