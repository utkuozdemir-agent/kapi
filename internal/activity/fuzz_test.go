package activity_test

import (
	"testing"
	"time"

	"github.com/utkuozdemir/kapi/internal/activity"
)

func FuzzActivityStoreQuery(f *testing.F) {
	store := activity.NewStore(50, func() time.Time {
		return time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	})
	defer func() { _ = store.Close() }()

	f.Add("alice", "cli", "m1", "/v1/chat/completions", "reservation", uint8(0), uint8(0), int64(200))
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
