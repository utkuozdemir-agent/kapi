package admin

import (
	"context"
	"time"

	"github.com/utkuozdemir/kapi/api"
	"github.com/utkuozdemir/kapi/internal/activity"
)

func parseUsageRange(raw *api.UsageRange) (api.UsageRange, time.Duration) {
	if raw == nil {
		return api.N7d, 7 * 24 * time.Hour
	}

	switch *raw {
	case api.N24h:
		return api.N24h, 24 * time.Hour
	case api.N30d:
		return api.N30d, 30 * 24 * time.Hour
	case api.N7d:
		return api.N7d, 7 * 24 * time.Hour
	default:
		return api.N7d, 7 * 24 * time.Hour
	}
}

func (c controlAPI) GetUsage(
	_ context.Context, req api.GetUsageRequestObject,
) (api.GetUsageResponseObject, error) {
	rangeLabel, span := parseUsageRange(req.Params.Range)
	now := c.s.engine.Snapshot().Now

	q := activity.UsageQuery{
		Since: now.Add(-span),
		Until: now,
	}
	if req.Params.GroupBy != nil {
		q.GroupBy = activity.UsageGroupBy(*req.Params.GroupBy)
	}
	if req.Params.User != nil {
		q.User = *req.Params.User
	}
	if req.Params.Client != nil {
		q.Client = *req.Params.Client
	}
	if req.Params.Model != nil {
		q.Model = *req.Params.Model
	}
	if req.Params.Kind != nil {
		q.Kind = activity.Kind(*req.Params.Kind)
	}

	var rep activity.UsageReport
	if c.s.activity != nil {
		rep = c.s.activity.Usage(q)
	}

	return api.GetUsage200JSONResponse(toAPIUsageReport(rangeLabel, rep)), nil
}

func (c controlAPI) GetSharedUsage(
	_ context.Context, req api.GetSharedUsageRequestObject,
) (api.GetSharedUsageResponseObject, error) {
	rangeLabel, span := parseUsageRange(req.Params.Range)
	target := ""
	if req.Params.User != nil {
		target = *req.Params.User
	}

	var modelFilter func(string) bool
	if target != "" {
		modelFilter = c.s.engine.ModelAccessChecker(target)
	}

	return api.GetSharedUsage200JSONResponse(c.s.buildSharedUsageData(rangeLabel, span, target, modelFilter)), nil
}

func (s *Server) buildSharedUsageData(
	rangeLabel api.UsageRange, span time.Duration, targetUser string, modelFilter func(string) bool,
) api.SharedUsageReport {
	now := s.engine.Snapshot().Now

	var rep activity.UsageReport
	if s.activity != nil {
		rep = s.activity.Usage(activity.UsageQuery{
			Since:       now.Add(-span),
			Until:       now,
			GroupBy:     activity.GroupByUser,
			ModelFilter: modelFilter,
		})
	}

	var sharedOldest *time.Time
	if !rep.OldestAt.IsZero() {
		// Round down to the bucket boundary so shared output never reveals a raw request timestamp.
		t := rep.OldestAt.Truncate(rep.Bucket)
		sharedOldest = &t
	}

	out := api.SharedUsageReport{
		Range:         rangeLabel,
		Since:         rep.Since,
		Until:         rep.Until,
		OldestAt:      sharedOldest,
		BucketSeconds: int(rep.Bucket.Seconds()),
		Server: api.SharedUsageSummary{
			Requests:        rep.Summary.Requests,
			InputTokens:     rep.Summary.InputTokens,
			CacheReadTokens: rep.Summary.CacheReadTokens,
			OutputTokens:    rep.Summary.OutputTokens,
			TotalTokens:     rep.Summary.TotalTokens,
			CacheHitRate:    rep.Summary.CacheHitRate,
			ActiveSeconds:   rep.Summary.ActiveSeconds,
			AvgDecodeTps:    rep.Summary.AvgDecodeTPS,
			TtftP50Ms:       rep.Summary.TTFTP50Ms,
			TtftP95Ms:       rep.Summary.TTFTP95Ms,
			ActiveUsers:     rep.Summary.ActiveUsers,
			ActiveModels:    rep.Summary.ActiveModels,
		},
		Timeseries:  toAPISharedTimeseries(rep.Timeseries),
		Leaderboard: make([]api.SharedUserEntry, 0, len(rep.Users)),
		Models:      toAPISharedModelUsage(rep.Models),
		Kinds:       toAPIKindUsage(rep.Kinds),
	}

	for _, u := range rep.Users {
		// Never expose users whose only activity in the window was denied requests.
		if u.Requests == 0 {
			continue
		}

		out.Leaderboard = append(out.Leaderboard, api.SharedUserEntry{
			User:          u.UserID,
			UserName:      u.UserName,
			Requests:      u.Requests,
			InputTokens:   u.InputTokens,
			OutputTokens:  u.OutputTokens,
			TotalTokens:   u.TotalTokens,
			ActiveSeconds: u.ActiveSeconds,
			ActiveShare:   u.ActiveShare,
		})
	}

	if targetUser != "" && s.activity != nil {
		if userSnap, ok := s.findUserSnapshot(targetUser); ok {
			selfRep := s.activity.Usage(activity.UsageQuery{
				Since:       now.Add(-span),
				Until:       now,
				GroupBy:     activity.GroupByModel,
				User:        targetUser,
				ModelFilter: modelFilter,
			})
			rejections := make([]api.SharedRejectionEntry, 0, len(selfRep.Denials))
			for _, d := range selfRep.Denials {
				rejections = append(rejections, api.SharedRejectionEntry{
					Code:  d.Reason,
					Count: d.Count,
					Share: d.Share,
				})
			}
			out.Self = &api.SharedSelfUsage{
				User:          targetUser,
				UserName:      userSnap,
				Requests:      selfRep.Summary.Requests,
				TotalTokens:   selfRep.Summary.TotalTokens,
				CacheHitRate:  selfRep.Summary.CacheHitRate,
				ActiveSeconds: selfRep.Summary.ActiveSeconds,
				Rejections:    rejections,
			}
		}
	}

	return out
}

func (s *Server) findUserSnapshot(id string) (string, bool) {
	for _, u := range s.engine.Snapshot().Users {
		if u.ID == id {
			return u.Name, true
		}
	}

	return "", false
}

func toAPIUsageReport(rangeLabel api.UsageRange, rep activity.UsageReport) api.UsageReport {
	users := make([]api.UserUsage, 0, len(rep.Users))
	for _, u := range rep.Users {
		users = append(users, api.UserUsage{
			User:            u.UserID,
			UserName:        u.UserName,
			Requests:        u.Requests,
			Denied:          u.Denied,
			Errors:          u.Errors,
			InputTokens:     u.InputTokens,
			CacheReadTokens: u.CacheReadTokens,
			OutputTokens:    u.OutputTokens,
			TotalTokens:     u.TotalTokens,
			CacheHitRate:    u.CacheHitRate,
			ActiveSeconds:   u.ActiveSeconds,
			ActiveShare:     u.ActiveShare,
			FavoriteModel:   optional(u.FavoriteModel),
		})
	}

	denials := make([]api.DenialUsage, 0, len(rep.Denials))
	for _, d := range rep.Denials {
		denials = append(denials, api.DenialUsage{
			Reason: d.Reason,
			Count:  d.Count,
			Share:  d.Share,
		})
	}

	return api.UsageReport{
		Range:         rangeLabel,
		Since:         rep.Since,
		Until:         rep.Until,
		OldestAt:      optional(rep.OldestAt),
		BucketSeconds: int(rep.Bucket.Seconds()),
		GroupBy:       api.UsageGroupBy(rep.GroupBy),
		Summary: api.UsageSummary{
			Requests:          rep.Summary.Requests,
			Denied:            rep.Summary.Denied,
			Errors:            rep.Summary.Errors,
			InputTokens:       rep.Summary.InputTokens,
			CacheReadTokens:   rep.Summary.CacheReadTokens,
			OutputTokens:      rep.Summary.OutputTokens,
			TotalTokens:       rep.Summary.TotalTokens,
			CacheHitRate:      rep.Summary.CacheHitRate,
			ActiveSeconds:     rep.Summary.ActiveSeconds,
			AvgDecodeTps:      rep.Summary.AvgDecodeTPS,
			TtftP50Ms:         rep.Summary.TTFTP50Ms,
			TtftP95Ms:         rep.Summary.TTFTP95Ms,
			ActiveUsers:       rep.Summary.ActiveUsers,
			ActiveModels:      rep.Summary.ActiveModels,
			HasPrevWindow:     rep.Summary.HasPrevWindow,
			PrevRequests:      rep.Summary.PrevRequests,
			PrevTotalTokens:   rep.Summary.PrevTotalTokens,
			PrevActiveSeconds: rep.Summary.PrevActiveSeconds,
			PrevCacheHitRate:  rep.Summary.PrevCacheHitRate,
		},
		Timeseries: toAPIUsageTimeseries(rep.Timeseries),
		Users:      users,
		Models:     toAPIModelUsage(rep.Models),
		Kinds:      toAPIKindUsage(rep.Kinds),
		Denials:    denials,
	}
}

func toAPISharedTimeseries(ts activity.UsageTimeseries) api.SharedUsageTimeseries {
	timestamps := ts.Timestamps
	if timestamps == nil {
		timestamps = []time.Time{}
	}

	n := len(timestamps)
	reqs := make([]int64, n)
	toks := make([]int64, n)
	inTok := make([]int64, n)
	outTok := make([]int64, n)
	cacheTok := make([]int64, n)
	for _, s := range ts.Series {
		for i := range min(n, len(s.Requests)) {
			reqs[i] += s.Requests[i]
			toks[i] += s.Tokens[i]
			inTok[i] += s.InputTokens[i]
			outTok[i] += s.OutputTokens[i]
			cacheTok[i] += s.CacheReadTokens[i]
		}
	}

	return api.SharedUsageTimeseries{
		Timestamps:      timestamps,
		Requests:        reqs,
		Tokens:          toks,
		InputTokens:     inTok,
		OutputTokens:    outTok,
		CacheReadTokens: cacheTok,
	}
}

func toAPISharedModelUsage(models []activity.ModelUsage) []api.SharedModelUsage {
	out := make([]api.SharedModelUsage, 0, len(models))
	for _, m := range models {
		kind := api.ModelKind(m.Kind)
		if kind == "" {
			kind = api.Chat
		}
		out = append(out, api.SharedModelUsage{
			Model:           m.Model,
			Kind:            kind,
			Requests:        m.Requests,
			InputTokens:     m.InputTokens,
			CacheReadTokens: m.CacheReadTokens,
			OutputTokens:    m.OutputTokens,
			TotalTokens:     m.TotalTokens,
			CacheHitRate:    m.CacheHitRate,
			ActiveSeconds:   m.ActiveSeconds,
			DecodeTps:       m.DecodeTPS,
			TtftP50Ms:       m.TTFTP50Ms,
			TtftP95Ms:       m.TTFTP95Ms,
			StreamSamples:   m.StreamSamples,
		})
	}
	return out
}

func toAPIUsageTimeseries(ts activity.UsageTimeseries) api.UsageTimeseries {
	timestamps := ts.Timestamps
	if timestamps == nil {
		timestamps = []time.Time{}
	}
	inTok := ts.BucketInputTokens
	if inTok == nil {
		inTok = []int64{}
	}
	cacheTok := ts.BucketCacheReadTokens
	if cacheTok == nil {
		cacheTok = []int64{}
	}
	series := make([]api.UsageSeries, 0, len(ts.Series))
	for _, s := range ts.Series {
		series = append(series, api.UsageSeries{
			Key:             s.Key,
			Label:           s.Label,
			Requests:        s.Requests,
			Tokens:          s.Tokens,
			InputTokens:     s.InputTokens,
			OutputTokens:    s.OutputTokens,
			CacheReadTokens: s.CacheReadTokens,
		})
	}
	return api.UsageTimeseries{
		Timestamps:            timestamps,
		Series:                series,
		BucketInputTokens:     inTok,
		BucketCacheReadTokens: cacheTok,
	}
}

func toAPIModelUsage(models []activity.ModelUsage) []api.ModelUsage {
	out := make([]api.ModelUsage, 0, len(models))
	for _, m := range models {
		kind := api.ModelKind(m.Kind)
		if kind == "" {
			kind = api.Chat
		}
		out = append(out, api.ModelUsage{
			Model:           m.Model,
			Kind:            kind,
			Upstream:        optional(m.Upstream),
			Requests:        m.Requests,
			Errors:          m.Errors,
			InputTokens:     m.InputTokens,
			CacheReadTokens: m.CacheReadTokens,
			OutputTokens:    m.OutputTokens,
			TotalTokens:     m.TotalTokens,
			CacheHitRate:    m.CacheHitRate,
			ActiveSeconds:   m.ActiveSeconds,
			DecodeTps:       m.DecodeTPS,
			TtftP50Ms:       m.TTFTP50Ms,
			TtftP95Ms:       m.TTFTP95Ms,
			StreamSamples:   m.StreamSamples,
		})
	}
	return out
}

func toAPIKindUsage(kinds []activity.KindUsage) []api.KindUsage {
	out := make([]api.KindUsage, 0, len(kinds))
	for _, k := range kinds {
		kind := api.ModelKind(k.Kind)
		if kind == "" {
			kind = api.Chat
		}
		out = append(out, api.KindUsage{
			Kind:          kind,
			Requests:      k.Requests,
			TotalTokens:   k.TotalTokens,
			ActiveSeconds: k.ActiveSeconds,
		})
	}
	return out
}
