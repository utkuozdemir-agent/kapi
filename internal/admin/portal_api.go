package admin

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/utkuozdemir/kapi/api"
	portalapi "github.com/utkuozdemir/kapi/api/portal"
	"github.com/utkuozdemir/kapi/internal/activity"
	"github.com/utkuozdemir/kapi/internal/config"
	"github.com/utkuozdemir/kapi/internal/policy"
)

type portalControlAPI struct {
	s *Server
}

func requirePortalCaller(ctx context.Context) (PortalCaller, error) {
	caller, ok := callerFromContext(ctx)
	if !ok || caller.UserID == "" {
		return PortalCaller{}, &apiError{
			status: http.StatusUnauthorized,
			code:   "unauthorized",
			msg:    "missing authenticated portal caller",
		}
	}

	return caller, nil
}

func (c portalControlAPI) GetMyStatus(
	ctx context.Context, _ portalapi.GetMyStatusRequestObject,
) (portalapi.GetMyStatusResponseObject, error) {
	caller, err := requirePortalCaller(ctx)
	if err != nil {
		return nil, err
	}

	c.s.maybeLazyRefresh(ctx)

	return portalapi.GetMyStatus200JSONResponse(c.s.buildMemberStatus(caller)), nil
}

func (c portalControlAPI) ListMyActivity(
	ctx context.Context, req portalapi.ListMyActivityRequestObject,
) (portalapi.ListMyActivityResponseObject, error) {
	caller, err := requirePortalCaller(ctx)
	if err != nil {
		return nil, err
	}

	q := activity.Query{
		User:               caller.UserID,
		ScopeSummaryToUser: true,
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
	if req.Params.Endpoint != nil {
		q.Endpoint = *req.Params.Endpoint
	}
	if req.Params.Result != nil {
		q.Result = activity.ResultFilter(*req.Params.Result)
	}
	if req.Params.Reason != nil {
		q.Reason = *req.Params.Reason
	}
	if req.Params.Since != nil {
		q.Since = *req.Params.Since
	}
	if req.Params.Until != nil {
		q.Until = *req.Params.Until
	}
	if req.Params.Sort != nil {
		q.Sort = activity.SortOrder(*req.Params.Sort)
	}
	if req.Params.Before != nil {
		q.Before = uint64(*req.Params.Before) //nolint:gosec // schema requires >= 1
	}
	if req.Params.After != nil {
		q.After = uint64(*req.Params.After) //nolint:gosec // schema requires >= 1
	}
	if req.Params.Limit != nil {
		q.Limit = *req.Params.Limit
	}

	var page activity.Page
	if c.s.activity != nil {
		page = c.s.activity.Query(q)
	} else {
		page.Events = []activity.Record{}
	}

	out := portalapi.ActivityPage{
		Total:      page.Total,
		Denied:     page.Denied,
		Matched:    page.Matched,
		Capacity:   0,
		OldestAt:   optional(page.OldestAt),
		NextBefore: optional(int64(page.NextBefore)), //nolint:gosec // monotonic ID fits in int64
		Events:     make([]portalapi.ActivityEvent, 0, len(page.Events)),
	}
	isAdmin := caller.Role == config.RoleAdmin
	for _, rec := range page.Events {
		out.Events = append(out.Events, toPortalActivityEvent(rec, isAdmin))
	}

	return portalapi.ListMyActivity200JSONResponse(out), nil
}

func (c portalControlAPI) GetMyActivity(
	ctx context.Context, req portalapi.GetMyActivityRequestObject,
) (portalapi.GetMyActivityResponseObject, error) {
	caller, err := requirePortalCaller(ctx)
	if err != nil {
		return nil, err
	}

	if c.s.activity == nil {
		return nil, &apiError{status: http.StatusNotFound, code: "not_found", msg: "activity event not found"}
	}

	rec, ok := c.s.activity.Get(uint64(req.Id)) //nolint:gosec // schema requires id >= 1
	if !ok || rec.UserID != caller.UserID {
		return nil, &apiError{status: http.StatusNotFound, code: "not_found", msg: "activity event not found"}
	}

	return portalapi.GetMyActivity200JSONResponse(toPortalActivityEvent(rec, caller.Role == config.RoleAdmin)), nil
}

func (c portalControlAPI) GetMyUsage(
	ctx context.Context, req portalapi.GetMyUsageRequestObject,
) (portalapi.GetMyUsageResponseObject, error) {
	caller, err := requirePortalCaller(ctx)
	if err != nil {
		return nil, err
	}

	var rawRange *api.UsageRange
	if req.Params.Range != nil {
		r := api.UsageRange(*req.Params.Range)
		rawRange = &r
	}
	rangeLabel, span := parseUsageRange(rawRange)
	now := c.s.engine.Snapshot().Now

	groupBy := activity.GroupByModel
	if req.Params.GroupBy != nil {
		groupBy = activity.UsageGroupBy(*req.Params.GroupBy)
	}

	q := activity.UsageQuery{
		Since:   now.Add(-span),
		Until:   now,
		GroupBy: groupBy,
		User:    caller.UserID,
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
	if req.Params.Endpoint != nil {
		q.Endpoint = *req.Params.Endpoint
	}
	if req.Params.Stream != nil {
		q.Stream = req.Params.Stream
	}
	if req.Params.TzOffsetMinutes != nil {
		q.TZOffsetMinutes = *req.Params.TzOffsetMinutes
	}

	var rep activity.UsageReport
	if c.s.activity != nil {
		rep = c.s.activity.Usage(q)
	}
	if !rep.OldestAt.IsZero() && rep.Bucket > 0 {
		rep.OldestAt = rep.OldestAt.Truncate(rep.Bucket)
	}

	var out portalapi.UsageReport
	if err = remarshal(toAPIUsageReport(rangeLabel, rep), &out); err != nil {
		return nil, err
	}

	return portalapi.GetMyUsage200JSONResponse(out), nil
}

func (c portalControlAPI) GetPortalSharedUsage(
	ctx context.Context, req portalapi.GetPortalSharedUsageRequestObject,
) (portalapi.GetPortalSharedUsageResponseObject, error) {
	caller, err := requirePortalCaller(ctx)
	if err != nil {
		return nil, err
	}

	var rawRange *api.UsageRange
	if req.Params.Range != nil {
		r := api.UsageRange(*req.Params.Range)
		rawRange = &r
	}
	rangeLabel, span := parseUsageRange(rawRange)
	tzOffset := 0
	if req.Params.TzOffsetMinutes != nil {
		tzOffset = *req.Params.TzOffsetMinutes
	}
	modelFilter := c.s.engine.ModelAccessChecker(caller.UserID)
	shared := c.s.buildSharedUsageData(rangeLabel, span, caller.UserID, tzOffset, modelFilter)

	var out portalapi.SharedUsageReport
	if err = remarshal(shared, &out); err != nil {
		return nil, err
	}

	return portalapi.GetPortalSharedUsage200JSONResponse(out), nil
}

func (c portalControlAPI) CancelMyRequest(
	ctx context.Context, req portalapi.CancelMyRequestRequestObject,
) (portalapi.CancelMyRequestResponseObject, error) {
	caller, err := requirePortalCaller(ctx)
	if err != nil {
		return nil, err
	}

	if !c.s.engine.CancelUserRequest(caller.UserID, uint64(req.Id)) { //nolint:gosec // schema requires id >= 1
		return nil, &apiError{status: http.StatusNotFound, code: "not_found", msg: "active request not found"}
	}

	return portalapi.CancelMyRequest204Response{}, nil
}

func (c portalControlAPI) CreateMyAPIKey(
	ctx context.Context, req portalapi.CreateMyAPIKeyRequestObject,
) (portalapi.CreateMyAPIKeyResponseObject, error) {
	caller, err := requirePortalCaller(ctx)
	if err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, badRequest("request body is required")
	}

	cl, secret, err := c.s.engine.CreateUserAPIKey(caller.UserID, req.Body.Name)
	if err != nil {
		return nil, err
	}

	return portalapi.CreateMyAPIKey201JSONResponse{
		Client: portalapi.Client{
			Id: cl.ID,
			Key: &portalapi.APIKeyMetadata{
				Name:      cl.Key.Name,
				Prefix:    cl.Key.Prefix,
				CreatedAt: cl.Key.CreatedAt,
			},
		},
		Secret: secret,
	}, nil
}

func (c portalControlAPI) RevokeMyAPIKey(
	ctx context.Context, req portalapi.RevokeMyAPIKeyRequestObject,
) (portalapi.RevokeMyAPIKeyResponseObject, error) {
	caller, err := requirePortalCaller(ctx)
	if err != nil {
		return nil, err
	}

	if err := c.s.engine.RevokeAPIKey(req.Id, caller.UserID); err != nil {
		return nil, err
	}

	return portalapi.RevokeMyAPIKey204Response{}, nil
}

func sanitizePublicProxyURL(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return ""
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return ""
	}

	return trimmed
}

func remarshal(src, dst any) error {
	raw, err := json.Marshal(src)
	if err != nil {
		return err
	}

	return json.Unmarshal(raw, dst)
}

func redactActivityReasonDetail(reason, detail string, isAdmin bool) *string {
	if isAdmin {
		return optional(detail)
	}
	switch reason {
	case "exclusive", "auto_reserve", "reservation": // stored records of older versions have the last two
		return nil
	default:
		return optional(detail)
	}
}

func (s *Server) adminUserSet() map[string]bool {
	snap := s.engine.Snapshot()
	admins := make(map[string]bool, len(snap.Users))
	for _, u := range snap.Users {
		if u.Role == config.RoleAdmin {
			admins[u.ID] = true
		}
	}

	return admins
}

func toPortalActivityEvent(rec activity.Record, isAdmin bool) portalapi.ActivityEvent {
	var listener *portalapi.ActivityEventListener
	if rec.Listener != "" {
		l := portalapi.ActivityEventListener(rec.Listener)
		listener = &l
	}

	kind := portalapi.Chat
	if rec.Kind != "" {
		kind = portalapi.ModelKind(rec.Kind)
	}

	ev := portalapi.ActivityEvent{
		Id:           int64(rec.ID), //nolint:gosec // monotonic ID fits in int64
		At:           rec.At,
		Upstream:     rec.Upstream,
		Listener:     listener,
		User:         rec.UserID,
		UserName:     rec.UserName,
		Client:       rec.ClientID,
		Model:        rec.Model,
		Endpoint:     rec.Endpoint,
		Kind:         kind,
		Stream:       rec.Stream,
		Status:       rec.Status,
		Denied:       rec.Denied,
		Reason:       optional(rec.Reason),
		ReasonDetail: redactActivityReasonDetail(rec.Reason, rec.ReasonDetail, isAdmin),
	}
	if rec.RuntimeState != "" {
		rs := portalapi.ModelLoadState(rec.RuntimeState)
		ev.RuntimeState = &rs
	}
	if rec.Duration > 0 {
		ms := rec.Duration.Milliseconds()
		ev.DurationMs = &ms
	}
	if rec.LeaseDuration > 0 && rec.Duration > rec.LeaseDuration {
		ms := (rec.Duration - rec.LeaseDuration).Milliseconds()
		ev.QueuedMs = &ms
	}
	if rec.TTFT > 0 {
		ms := rec.TTFT.Milliseconds()
		ev.TtftMs = &ms
	}
	if rec.DecodeSeconds > 0 {
		ds := rec.DecodeSeconds
		ev.DecodeSeconds = &ds
	}
	if rec.HasUsage {
		in := rec.InputTokens
		cr := rec.CacheReadTokens
		out := rec.OutputTokens
		ev.InputTokens = &in
		ev.CacheReadTokens = &cr
		ev.OutputTokens = &out
	}

	return ev
}

func (s *Server) buildMemberStatus(caller PortalCaller) portalapi.MemberStatus {
	snap := s.engine.Snapshot()
	allowedModels := s.engine.AllowedModelsForUser(caller.UserID)

	ver := s.meta.Version
	if ver == "" {
		ver = "dev"
	}

	me, meBudgets := buildMemberCaller(snap, caller)
	upGroupMap := s.upstreamGroupMap()
	memberGroups := s.buildMemberGroups(
		snap,
		caller.UserID,
		allowedModels,
		me.Role == portalapi.Admin,
		upGroupMap,
		meBudgets,
	)
	myReqs, activeUsers := buildMemberActivitySummary(snap.ActiveRequestList, caller.UserID, me.Role == portalapi.Admin)
	topUpstream, upstreams := s.buildMemberUpstreams(snap, allowedModels, upGroupMap)
	models := s.buildMemberModels(snap, allowedModels, me.Role == portalapi.Admin, upGroupMap)

	maxAPIKeys := s.engine.MaxUserAPIKeys()
	var proxyURL *string
	if maxAPIKeys > 0 || slices.ContainsFunc(me.Clients, func(c portalapi.Client) bool { return c.Key != nil }) {
		proxyURL = optional(sanitizePublicProxyURL(s.meta.ProxyURL))
	}

	conc := portalapi.Concurrency{
		InFlight: snap.TotalActiveInFlight,
		Counted:  snap.CountedActiveInFlight,
		Max:      snap.MaxConcurrentRequests,
	}
	if snap.LiveStreamingRequests > 0 {
		st := snap.LiveStreamingRequests
		conc.Streaming = &st
	}
	if snap.LiveStreamedTokens > 0 {
		toks := snap.LiveStreamedTokens
		conc.StreamedTokens = &toks
	}

	accessLevel := memberAccessLevel(snap.AccessLevels, caller.UserID)
	if memberGroups != nil {
		conc.InFlight = 0 // only of the groups which the member can see
		for _, g := range *memberGroups {
			conc.InFlight += g.Concurrency.InFlight
		}
		if len(*memberGroups) == 1 {
			g0 := (*memberGroups)[0]
			accessLevel = g0.AccessLevel
			conc.Counted = g0.Concurrency.Counted
			conc.Max = g0.Concurrency.Max
		} else {
			accessLevel = nil
			conc.Counted = 0
			conc.Max = 0
		}
	}

	return portalapi.MemberStatus{
		Version: ver,
		Now:     snap.Now,
		Me:      me,
		Maintenance: portalapi.Maintenance{
			Enabled: snap.Maintenance,
			Reason:  optional(snap.MaintenanceReason),
		},
		Upstream:    topUpstream,
		Upstreams:   upstreams,
		Groups:      memberGroups,
		Concurrency: conc,
		AccessLevel: accessLevel,
		MaxApiKeys:  maxAPIKeys,
		ProxyUrl:    proxyURL,
		Models:      models,
		Requests:    myReqs,
		Queue:       memberQueue(snap.QueuedRequests, caller.UserID),
		ActiveUsers: activeUsers,
	}
}

func (s *Server) upstreamGroupMap() map[string]string {
	m := make(map[string]string)
	if s.meta.Config != nil {
		for _, nu := range s.meta.Config.ResolvedUpstreams() {
			m[nu.ID] = nu.Config.Group
		}
	}

	return m
}

func visibleMemberGroups(
	snap policy.Snapshot,
	allowedModels map[string]bool,
	upstreamGroupMap map[string]string,
	isAdmin bool,
) map[string]bool {
	visible := make(map[string]bool)
	if isAdmin {
		for _, g := range snap.Groups {
			visible[g.ID] = true
		}

		return visible
	}

	for m, allowed := range allowedModels {
		if !allowed {
			continue
		}
		uid := snap.ModelUpstreams[m]
		if uid == "" {
			if cands := snap.ModelUpstreamLists[m]; len(cands) > 0 {
				uid = cands[0]
			}
		}
		if gid := upstreamGroupMap[uid]; gid != "" {
			visible[gid] = true
		}
	}

	return visible
}

// memberAccessLevel returns the caller's own level, and how many users have a higher one.
func memberAccessLevel(levels []policy.AccessLevelStatus, callerID string) *portalapi.MemberAccessLevel {
	for _, al := range levels {
		if al.UserID == callerID {
			return &portalapi.MemberAccessLevel{
				Level: portalapi.MemberAccessLevelLevel(al.Level),
				Until: optional(al.Until.UTC()),
			}
		}
	}

	return nil
}

// memberQueue returns the waiting requests of the caller. The requests of other users stay hidden.
func memberQueue(list []policy.QueuedRequestSnapshot, callerID string) *[]portalapi.MemberQueuedRequest {
	var out []portalapi.MemberQueuedRequest
	for _, q := range list {
		if q.UserID != callerID {
			continue
		}
		out = append(out, portalapi.MemberQueuedRequest{
			Id:        int64(q.ID), //nolint:gosec // request IDs are a counter that never reaches 2^63
			Client:    q.ClientID,
			Model:     q.Model,
			Group:     q.Group,
			QueuedAt:  q.QueuedAt,
			TimeoutAt: q.TimeoutAt,
			Reason:    portalapi.MemberQueuedRequestReason(q.Reason),
		})
	}
	if len(out) == 0 {
		return nil
	}

	return &out
}

func applyMemberGroupAccess(
	out *portalapi.MemberGroupStatus,
	g policy.GroupSnapshot,
	state policy.AccessState,
	pauseReason string,
	isAdmin bool,
) {
	switch state {
	case policy.AccessAllowed:
		out.Access = portalapi.MemberGroupStatusAccessAllowed
		out.Available = true
		out.Status = optional("available")
	case policy.AccessLow:
		out.Access = portalapi.MemberGroupStatusAccessLow
		out.Available = true
		out.Status = optional("low")
	case policy.AccessHigh:
		out.Access = portalapi.MemberGroupStatusAccessHigh
		out.Available = true
		out.Status = optional("high")
	case policy.AccessTop:
		out.Access = portalapi.MemberGroupStatusAccessTop
		out.Available = true
		out.Status = optional("top")
	case policy.AccessExclusive:
		out.Access = portalapi.MemberGroupStatusAccessExclusive
		out.Available = true
		out.Status = optional("exclusive")
	case policy.AccessDeniedExclusive:
		out.Access = portalapi.MemberGroupStatusAccessWaiting
		out.Available = false
		out.Status = optional("exclusive_by_other")
		holder := g.AccessLevels[0] // exclusive is the highest level
		if isAdmin {
			out.Holder = optional(holder.UserName)
		}
		out.AvailableAt = optional(holder.Until.UTC())
	case policy.AccessDeniedBlocked, policy.AccessDeniedBlockedIndef:
		out.Access = portalapi.MemberGroupStatusAccessPaused
		out.Available = false
		out.Status = optional("paused")
		out.Reason = optional(pauseReason)
	}
}

func (s *Server) buildMemberGroups(
	snap policy.Snapshot,
	callerID string,
	allowedModels map[string]bool,
	isAdmin bool,
	upGroupMap map[string]string,
	budgets []policy.BudgetStatus,
) *[]portalapi.MemberGroupStatus {
	if len(snap.Groups) <= 1 {
		return nil
	}

	var pauseReason string
	for _, u := range snap.Users {
		if u.ID == callerID {
			pauseReason = u.PauseReason
			break
		}
	}

	var exhaustedBudget *policy.BudgetStatus
	for i := range budgets {
		if !budgets[i].Exhausted {
			continue
		}
		if exhaustedBudget == nil || budgets[i].AvailableAt > exhaustedBudget.AvailableAt {
			exhaustedBudget = &budgets[i]
		}
	}

	visibleGroups := visibleMemberGroups(snap, allowedModels, upGroupMap, isAdmin)
	out := make([]portalapi.MemberGroupStatus, 0, len(snap.Groups))
	for _, g := range snap.Groups {
		if !visibleGroups[g.ID] {
			continue
		}
		item := portalapi.MemberGroupStatus{
			Id:        g.ID,
			Name:      g.Name,
			Access:    portalapi.MemberGroupStatusAccessAllowed,
			Available: true,
			Status:    optional("available"),
			Concurrency: portalapi.Concurrency{
				InFlight: g.TotalActiveInFlight,
				Counted:  g.CountedActiveInFlight,
				Max:      g.MaxConcurrentRequests,
			},
		}
		item.AccessLevel = memberAccessLevel(g.AccessLevels, callerID)
		if g.QueuedRequests > 0 {
			q := g.QueuedRequests
			item.QueuedRequests = &q
		}
		applyMemberGroupStatus(&item, snap, g, callerID, pauseReason, exhaustedBudget, isAdmin)
		out = append(out, item)
	}

	return &out
}

func buildMemberCaller(
	snap policy.Snapshot,
	caller PortalCaller,
) (portalapi.MemberCaller, []policy.BudgetStatus) {
	var meSnap policy.UserSnapshot
	foundMe := false
	for _, u := range snap.Users {
		if u.ID == caller.UserID {
			meSnap = u
			foundMe = true

			break
		}
	}

	access := portalapi.MemberCallerAccessAllowed
	switch meSnap.AccessState {
	case policy.AccessLow:
		access = portalapi.MemberCallerAccessLow
	case policy.AccessHigh:
		access = portalapi.MemberCallerAccessHigh
	case policy.AccessTop:
		access = portalapi.MemberCallerAccessTop
	case policy.AccessExclusive:
		access = portalapi.MemberCallerAccessExclusive
	case policy.AccessDeniedExclusive:
		access = portalapi.MemberCallerAccessWaiting
	case policy.AccessDeniedBlocked, policy.AccessDeniedBlockedIndef:
		access = portalapi.MemberCallerAccessPaused
	case policy.AccessAllowed:
		access = portalapi.MemberCallerAccessAllowed
	}

	clients := make([]portalapi.Client, 0, len(meSnap.Clients))
	for _, cl := range meSnap.Clients {
		entry := portalapi.Client{
			Id: cl.ID,
		}
		if cl.Key != nil {
			entry.Key = &portalapi.APIKeyMetadata{
				Name:      cl.Key.Name,
				Prefix:    cl.Key.Prefix,
				CreatedAt: cl.Key.CreatedAt,
			}
		}
		clients = append(clients, entry)
	}

	var pause *portalapi.Pause
	if meSnap.PausePreset != "" {
		pause = &portalapi.Pause{
			Until:  meSnap.PauseUntil,
			Reason: optional(meSnap.PauseReason),
		}
	}

	var availableAt *time.Time
	var indef *bool
	switch meSnap.AvailableAt {
	case -1:
		v := true
		indef = &v
	case 0:
	default:
		t := time.Unix(meSnap.AvailableAt, 0).UTC()
		availableAt = &t
	}

	role := portalapi.Member
	if caller.Role == "admin" || (foundMe && meSnap.Role == "admin") {
		role = portalapi.Admin
	}

	me := portalapi.MemberCaller{
		Id:              caller.UserID,
		Name:            caller.UserName,
		Role:            role,
		Client:          caller.ClientID,
		Access:          access,
		AvailableAt:     availableAt,
		Indefinite:      indef,
		Pause:           pause,
		Clients:         clients,
		SessionRequests: meSnap.SessionRequests,
		SessionTokens:   meSnap.SessionTokens,
	}
	if me.Name == "" && foundMe {
		me.Name = meSnap.Name
	}

	me.Budgets = mapUserBudgets( //nolint:dupl // the types of the two APIs differ
		meSnap.Budgets,
		func(bs policy.BudgetStatus, availAt, oldestExp, estExhaust *time.Time) portalapi.UserBudget {
			b := portalapi.UserBudget{
				Id:                    bs.ID,
				Label:                 bs.Label,
				WindowSeconds:         bs.WindowSeconds,
				UsedSeconds:           bs.UsedSeconds,
				LimitSeconds:          bs.LimitSeconds,
				Utilization:           bs.Utilization,
				Enforced:              bs.Enforced,
				Exhausted:             bs.Exhausted,
				AvailableAt:           availAt,
				OldestExpires:         oldestExp,
				EstimatedExhaustionAt: estExhaust,
			}
			if len(bs.Releases) > 0 {
				rels := make([]portalapi.BudgetRelease, 0, len(bs.Releases))
				for _, r := range bs.Releases {
					rels = append(rels, portalapi.BudgetRelease{At: time.Unix(r.At, 0).UTC(), Seconds: r.Seconds})
				}
				b.Releases = &rels
			}

			return b
		},
	)

	return me, meSnap.Budgets
}

func buildMemberActivitySummary(
	list []policy.ActiveRequestSnapshot, callerID string, isAdmin bool,
) ([]portalapi.ActiveRequest, []string) {
	activeByID := make(map[string]string)
	myReqs := []portalapi.ActiveRequest{}
	for _, r := range list {
		if r.UserID != "" && r.UserName != "" {
			activeByID[r.UserID] = r.UserName
		}
		if r.UserID == callerID {
			ar := portalapi.ActiveRequest{
				Id:           int64(r.ID), //nolint:gosec // monotonic ID fits in int64
				User:         r.UserID,
				UserName:     r.UserName,
				Client:       r.ClientID,
				Model:        r.Model,
				StartedAt:    r.StartedAt,
				FirstTokenAt: optional(r.FirstTokenAt),
			}
			if r.StreamedTokens > 0 {
				toks := r.StreamedTokens
				ar.StreamedTokens = &toks
			}
			myReqs = append(myReqs, ar)
		}
	}
	userIDs := make([]string, 0, len(activeByID))
	for uid := range activeByID {
		userIDs = append(userIDs, uid)
	}
	slices.Sort(userIDs)

	activeUsers := make([]string, 0, len(userIDs))
	if isAdmin {
		for _, uid := range userIDs {
			activeUsers = append(activeUsers, activeByID[uid])
		}
		slices.Sort(activeUsers)
	} else {
		peerIdx := 1
		for _, uid := range userIDs {
			if uid == callerID {
				activeUsers = append(activeUsers, activeByID[uid])
			} else {
				activeUsers = append(activeUsers, fmt.Sprintf("User #%d", peerIdx))
				peerIdx++
			}
		}
	}

	return myReqs, activeUsers
}

func applyMemberGroupStatus(
	item *portalapi.MemberGroupStatus,
	snap policy.Snapshot,
	g policy.GroupSnapshot,
	callerID, pauseReason string,
	exhaustedBudget *policy.BudgetStatus,
	isAdmin bool,
) {
	if snap.Maintenance {
		item.Access = portalapi.MemberGroupStatusAccessWaiting
		item.Available = false
		item.Status = optional("maintenance")
		item.Reason = optional(snap.MaintenanceReason)
		v := true
		item.Indefinite = &v
		return
	}
	if stMap := snap.GroupUserAccess[g.ID]; stMap != nil {
		applyMemberGroupAccess(item, g, stMap[callerID], pauseReason, isAdmin)
	}
	if item.Available && exhaustedBudget != nil {
		item.Available = false
		item.Status = optional("budget_exhausted")
		item.Reason = optional(exhaustedBudget.Label + " exhausted")
		if exhaustedBudget.AvailableAt > 0 {
			t := time.Unix(exhaustedBudget.AvailableAt, 0).UTC()
			item.AvailableAt = &t
		}
	}
}

func (s *Server) buildMemberUpstreams(
	snap policy.Snapshot, allowedModels map[string]bool, upGroupMap map[string]string,
) (portalapi.MemberUpstream, *[]portalapi.MemberUpstream) {
	// Count only models accessible to the caller so hidden model counts cannot leak.
	countsByUpstream := make(map[string]int)
	for _, m := range snap.DiscoveredModels {
		if !allowedModels[m] {
			continue
		}
		if upID := snap.ModelUpstreams[m]; upID != "" {
			countsByUpstream[upID]++
		}
	}

	topID := defaultUpstreamID(s.meta.UpstreamURL, snap.Upstreams)
	topCount := countsByUpstream[topID]
	if len(snap.Upstreams) <= 1 {
		topCount = len(allowedModels)
	}

	// Redacted upstream summaries: never expose internal URLs or raw error text.
	topUpstream := portalapi.MemberUpstream{
		Id:         optional(topID),
		Name:       optional(s.meta.UpstreamName),
		Type:       optional(s.meta.UpstreamType),
		Healthy:    snap.Upstream.Healthy,
		CheckedAt:  optional(snap.Upstream.LastCheck),
		ModelCount: optional(topCount),
	}

	var upstreams *[]portalapi.MemberUpstream
	if len(snap.Upstreams) > 0 {
		list := make([]portalapi.MemberUpstream, 0, len(snap.Upstreams))
		for _, u := range snap.Upstreams {
			list = append(list, portalapi.MemberUpstream{
				Id:         optional(u.ID),
				Name:       optional(u.Name),
				Type:       optional(u.Type),
				Group:      optional(upGroupMap[u.ID]),
				Healthy:    u.Healthy,
				CheckedAt:  optional(u.LastCheck),
				ModelCount: optional(countsByUpstream[u.ID]),
			})
		}
		upstreams = &list
	}

	return topUpstream, upstreams
}

func (s *Server) buildMemberModels(
	snap policy.Snapshot,
	allowedModels map[string]bool,
	isAdmin bool,
	upGroupMap map[string]string,
) []portalapi.MemberModel {
	allowedList := make([]string, 0, len(allowedModels))
	for _, m := range snap.DiscoveredModels {
		if allowedModels[m] {
			allowedList = append(allowedList, m)
		}
	}

	ranks, scoredTotal := computeOverallRanks(allowedList, s.meta.Models)
	models := make([]portalapi.MemberModel, 0, len(snap.DiscoveredModels))
	for _, m := range snap.DiscoveredModels {
		allowed := allowedModels[m]
		rank := 0
		if allowed {
			rank = ranks[m]
		}
		models = append(models, s.buildMemberModel(snap, m, allowed, isAdmin, rank, scoredTotal, upGroupMap))
	}

	return models
}

func (s *Server) buildMemberModel(
	snap policy.Snapshot,
	modelID string,
	allowed bool,
	isAdmin bool,
	rank int,
	scoredTotal int,
	upGroupMap map[string]string,
) portalapi.MemberModel {
	mc := s.meta.Models[modelID]
	kind := portalapi.Chat
	if mc.Kind != "" {
		kind = portalapi.ModelKind(mc.Kind)
	} else if dk := snap.ModelKinds[modelID]; dk != "" {
		kind = portalapi.ModelKind(dk)
	}

	var modelUpstreams *[]string
	var groupID string
	if allowed {
		if cands := snap.ModelUpstreamLists[modelID]; len(cands) > 1 {
			cp := slices.Clone(cands)
			modelUpstreams = &cp
		}
		if primary := snap.ModelUpstreams[modelID]; primary != "" {
			groupID = upGroupMap[primary]
		}
	}
	pm := portalapi.MemberModel{
		Id:        modelID,
		Enabled:   allowed,
		Kind:      &kind,
		Upstream:  optional(snap.ModelUpstreams[modelID]),
		Upstreams: modelUpstreams,
		Group:     optional(groupID),
		Url:       optional(resolveModelURL(modelID, mc.URL, s.meta.ModelURLTemplate)),
	}
	if isAdmin && !snap.ModelMemberEnabled[modelID] {
		v := true
		pm.AdminOnly = &v
	}
	if !snap.ModelMemberEnabled[modelID] && (isAdmin || !allowed) {
		pm.DisabledSince = optional(snap.ModelMemberChangedAt[modelID])
	}

	tags := make([]string, 0, len(mc.Tags))
	for _, raw := range mc.Tags {
		if t := strings.TrimSpace(raw); t != "" {
			tags = append(tags, t)
		}
	}
	if len(tags) > 0 {
		pm.Tags = &tags
	}

	if mc.Scores.HasAny() {
		ps := &portalapi.ModelScores{
			Overall: mc.Scores.Overall,
			Coding:  mc.Scores.Coding,
			General: mc.Scores.General,
			Source:  optional(strings.TrimSpace(mc.Scores.Source)),
			Url:     optional(strings.TrimSpace(mc.Scores.URL)),
		}
		if allowed && rank > 0 && scoredTotal >= 2 {
			ps.Rank = &rank
			ps.ScoredTotal = &scoredTotal
		}
		pm.Scores = ps
	}

	pm.ContextWindow = memberContextWindow(snap, modelID, mc, allowed)
	if mc.MaxOutputTokens != nil {
		pm.MaxOutputTokens = mc.MaxOutputTokens
	}
	caps := mc.Capabilities.MergeDefaults(snap.ModelCapabilities[modelID])
	if caps.HasAny() {
		pm.Capabilities = &portalapi.ModelCapabilities{
			Tools:     caps.Tools,
			Reasoning: caps.Reasoning,
			Vision:    caps.Vision,
		}
	}
	if allowed {
		if mr, ok := snap.ModelRuntime[modelID]; ok && mr.State != "" {
			pm.Runtime = &portalapi.MemberModelRuntime{
				State: portalapi.ModelLoadState(mr.State),
			}
		}
	}

	return pm
}

func memberContextWindow(snap policy.Snapshot, modelID string, mc config.ModelConfig, allowed bool) *int {
	if mc.ContextWindow != nil {
		return mc.ContextWindow
	}

	windows := snap.ModelContextWindows
	if !allowed {
		windows = snap.ModelFixedContexts // the others can reveal whether the model is loaded
	}

	if cw := windows[modelID]; cw > 0 {
		return &cw
	}

	return nil
}

// Keep in sync with web/src/portalPreview.ts (admin read-only "View as user" preview).
