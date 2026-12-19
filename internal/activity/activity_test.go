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
