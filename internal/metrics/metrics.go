package metrics

import (
	"slices"
	"strconv"
	"sync"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/utkuozdemir/kapi/internal/activity"
	"github.com/utkuozdemir/kapi/internal/policy"
)

// Collector owns all kapi Prometheus metrics, emitting policy and active-request
// snapshots fresh on every scrape to eliminate stale label churn.
type Collector struct {
	engine *policy.Engine

	mu        sync.Mutex
	initedTok map[policy.ActiveKey]struct{}

	requestsTotal       *prometheus.CounterVec
	inputTokensTotal    *prometheus.CounterVec
	cacheReadTokens     *prometheus.CounterVec
	outputTokensTotal   *prometheus.CounterVec
	streamOutputTokens  *prometheus.CounterVec
	decodeSecondsTotal  *prometheus.CounterVec
	ttftSeconds         *prometheus.HistogramVec
	requestDurationSecs *prometheus.HistogramVec
	deniedRequestsTotal *prometheus.CounterVec
	authRejectedTotal   *prometheus.CounterVec
	storageErrorsTotal  *prometheus.CounterVec

	reservationStateDesc      *prometheus.Desc
	reservationUntilDesc      *prometheus.Desc
	userInfoDesc              *prometheus.Desc
	userAccessStateDesc       *prometheus.Desc
	userAvailableAtDesc       *prometheus.Desc
	modelMemberEnabledDesc    *prometheus.Desc
	activeRequestsDesc        *prometheus.Desc
	activeSecondsTotalDesc    *prometheus.Desc
	maxConcurrentRequestsDesc *prometheus.Desc
	userBudgetUsedDesc        *prometheus.Desc
	userBudgetLimitDesc       *prometheus.Desc
	userBudgetAvailDesc       *prometheus.Desc
	upstreamMemoryUsedDesc    *prometheus.Desc
	upstreamMemoryLimitDesc   *prometheus.Desc
	modelLoadedDesc           *prometheus.Desc
	groupReservationStateDesc *prometheus.Desc
	groupReservationUntilDesc *prometheus.Desc
	groupMaxConcurrentDesc    *prometheus.Desc
	groupActiveRequestsDesc   *prometheus.Desc
	groupQueuedRequestsDesc   *prometheus.Desc
	groupUserAccessStateDesc  *prometheus.Desc
}

// New constructs a Collector and registers it with reg.
func New(engine *policy.Engine, reg prometheus.Registerer) *Collector {
	c := &Collector{
		engine:    engine,
		initedTok: make(map[policy.ActiveKey]struct{}),
		requestsTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "kapi_requests_total",
			Help: "Total inference requests handled by kapi.",
		}, []string{"user", "client", "model", "endpoint", "status"}),
		inputTokensTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "kapi_input_tokens_total",
			Help: "Total prompt input tokens (cached plus uncached) across all protocols.",
		}, []string{"user", "client", "model"}),
		cacheReadTokens: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "kapi_cache_read_input_tokens_total",
			Help: "Total prompt-cache read input tokens.",
		}, []string{"user", "client", "model"}),
		outputTokensTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "kapi_output_tokens_total",
			Help: "Total output tokens across all requests.",
		}, []string{"user", "client", "model"}),
		streamOutputTokens: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "kapi_stream_output_tokens_total",
			Help: "Total output tokens from streaming requests with a measurable decode interval.",
		}, []string{"user", "client", "model"}),
		decodeSecondsTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "kapi_decode_seconds_total",
			Help: "Total streaming decode seconds from first to last content delta.",
		}, []string{"user", "client", "model"}),
		ttftSeconds: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "kapi_ttft_seconds",
			Help:    "Time to first generated token delta for streaming requests, in seconds.",
			Buckets: []float64{0.02, 0.05, 0.1, 0.25, 0.5, 1, 2, 5, 15, 60},
		}, []string{"user", "client", "model"}),
		requestDurationSecs: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "kapi_request_duration_seconds",
			Help:    "End-to-end upstream inference request duration, in seconds.",
			Buckets: []float64{0.1, 0.5, 1, 2, 5, 15, 30, 60, 180, 600},
		}, []string{"user", "client", "model"}),
		deniedRequestsTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "kapi_denied_requests_total",
			Help: "Total inference requests denied by kapi policy.",
		}, []string{"user", "client", "model", "reason"}),
		authRejectedTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "kapi_auth_rejected_total",
			Help: "Total proxy requests rejected during authentication.",
		}, []string{"listener", "reason"}),
		storageErrorsTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "kapi_storage_errors_total",
			Help: "Total embedded request-event storage errors.",
		}, []string{"op"}),
		reservationStateDesc: prometheus.NewDesc(
			"kapi_reservation_state",
			"Whether the first group is held through Auto-Reserve: 0=open, 1=auto_reserve.",
			nil, nil,
		),
		reservationUntilDesc: prometheus.NewDesc(
			"kapi_reservation_until_timestamp_seconds",
			"Unix timestamp when the Auto-Reserve hold on the first group ends (0=open).",
			nil, nil,
		),
		userInfoDesc: prometheus.NewDesc(
			"kapi_user_info",
			"Static metadata for configured and runtime users (value is always 1).",
			[]string{"user", "name"},
			nil,
		),
		userAccessStateDesc: prometheus.NewDesc(
			"kapi_user_access_state",
			"Per-user access state: 0=allowed, 2=holding_auto_reserve, 4=denied_auto_reserve, 5=denied_blocked, 6=denied_blocked_indef.",
			[]string{"user"},
			nil,
		),
		userAvailableAtDesc: prometheus.NewDesc(
			"kapi_user_available_at_timestamp_seconds",
			"Earliest Unix timestamp when the user can run inference (0=now, -1=indefinite).",
			[]string{"user"}, nil,
		),
		modelMemberEnabledDesc: prometheus.NewDesc(
			"kapi_model_member_enabled",
			"Whether a model is enabled for member users (1=enabled, 0=disabled).",
			[]string{"model"}, nil,
		),
		activeRequestsDesc: prometheus.NewDesc(
			"kapi_active_requests",
			"Number of inference requests currently in flight.",
			[]string{"user", "client", "model"}, nil,
		),
		activeSecondsTotalDesc: prometheus.NewDesc(
			"kapi_request_active_seconds_total",
			"Cumulative active inference seconds (completed plus elapsed in-flight).",
			[]string{"user", "client", "model"}, nil,
		),
		maxConcurrentRequestsDesc: prometheus.NewDesc(
			"kapi_max_concurrent_requests",
			"Configured upstream concurrency limit (0=unlimited).",
			nil, nil,
		),
		userBudgetUsedDesc: prometheus.NewDesc(
			"kapi_user_budget_used_seconds",
			"Rolling active request seconds counted against a user budget.",
			[]string{"user", "budget"}, nil,
		),
		userBudgetLimitDesc: prometheus.NewDesc(
			"kapi_user_budget_limit_seconds",
			"Configured active request seconds limit for a user budget.",
			[]string{"user", "budget"}, nil,
		),
		userBudgetAvailDesc: prometheus.NewDesc(
			"kapi_user_budget_available_timestamp_seconds",
			"Unix timestamp when an exhausted user budget becomes available again (0=not exhausted).",
			[]string{"user", "budget"}, nil,
		),
		upstreamMemoryUsedDesc: prometheus.NewDesc(
			"kapi_upstream_memory_used_bytes",
			"Current model memory usage reported by the upstream backend, in bytes.",
			[]string{"upstream"}, nil,
		),
		upstreamMemoryLimitDesc: prometheus.NewDesc(
			"kapi_upstream_memory_limit_bytes",
			"Configured model memory ceiling reported by the upstream backend, in bytes.",
			[]string{"upstream"}, nil,
		),
		modelLoadedDesc: prometheus.NewDesc(
			"kapi_model_loaded",
			"Whether a model is currently loaded on a candidate upstream (1=loaded, 0=loading or unloaded).",
			[]string{"upstream", "model"}, nil,
		),
		groupReservationStateDesc: prometheus.NewDesc(
			"kapi_group_reservation_state",
			"Whether a group is held through Auto-Reserve: 0=open, 1=auto_reserve (emitted when multiple groups are configured).",
			[]string{"group"},
			nil,
		),
		groupReservationUntilDesc: prometheus.NewDesc(
			"kapi_group_reservation_until_timestamp_seconds",
			"Unix timestamp when the Auto-Reserve hold on a group ends (0=open; emitted when multiple groups are configured).",
			[]string{"group"},
			nil,
		),
		groupMaxConcurrentDesc: prometheus.NewDesc(
			"kapi_group_max_concurrent_requests",
			"Configured concurrency limit for a group (0=unlimited; emitted when multiple groups are configured).",
			[]string{"group"}, nil,
		),
		groupActiveRequestsDesc: prometheus.NewDesc(
			"kapi_group_active_requests",
			"Counted in-flight inference requests in a group (emitted when multiple groups are configured).",
			[]string{"group"}, nil,
		),
		groupQueuedRequestsDesc: prometheus.NewDesc(
			"kapi_group_queued_requests",
			"Number of inference requests currently waiting in the group concurrency queue.",
			[]string{"group"}, nil,
		),
		groupUserAccessStateDesc: prometheus.NewDesc(
			"kapi_group_user_access_state",
			"Per-group per-user access state: 0=allowed, 2=holding_auto_reserve, 4=denied_auto_reserve, 5=denied_blocked, 6=denied_blocked_indef (emitted when multiple groups are configured).",
			[]string{"group", "user"},
			nil,
		),
	}

	if reg != nil {
		reg.MustRegister(
			c,
			c.requestsTotal,
			c.inputTokensTotal,
			c.cacheReadTokens,
			c.outputTokensTotal,
			c.streamOutputTokens,
			c.decodeSecondsTotal,
			c.ttftSeconds,
			c.requestDurationSecs,
			c.deniedRequestsTotal,
			c.authRejectedTotal,
			c.storageErrorsTotal,
		)
	}

	return c
}

// Describe implements prometheus.Collector.
func (c *Collector) Describe(ch chan<- *prometheus.Desc) {
	ch <- c.reservationStateDesc
	ch <- c.reservationUntilDesc
	ch <- c.userInfoDesc
	ch <- c.userAccessStateDesc
	ch <- c.userAvailableAtDesc
	ch <- c.modelMemberEnabledDesc
	ch <- c.activeRequestsDesc
	ch <- c.activeSecondsTotalDesc
	ch <- c.maxConcurrentRequestsDesc
	ch <- c.userBudgetUsedDesc
	ch <- c.userBudgetLimitDesc
	ch <- c.userBudgetAvailDesc
	ch <- c.upstreamMemoryUsedDesc
	ch <- c.upstreamMemoryLimitDesc
	ch <- c.modelLoadedDesc
	ch <- c.groupReservationStateDesc
	ch <- c.groupReservationUntilDesc
	ch <- c.groupMaxConcurrentDesc
	ch <- c.groupActiveRequestsDesc
	ch <- c.groupQueuedRequestsDesc
	ch <- c.groupUserAccessStateDesc
}

// Collect emits fresh policy and active-request metrics on every Prometheus scrape.
func (c *Collector) Collect(ch chan<- prometheus.Metric) {
	snap := c.engine.Snapshot()

	state, until := holdGauges(snap.AutoReserveHold)
	ch <- prometheus.MustNewConstMetric(c.reservationStateDesc, prometheus.GaugeValue, state)
	ch <- prometheus.MustNewConstMetric(c.reservationUntilDesc, prometheus.GaugeValue, until)
	ch <- prometheus.MustNewConstMetric(
		c.maxConcurrentRequestsDesc, prometheus.GaugeValue, float64(snap.MaxConcurrentRequests),
	)

	for _, u := range snap.Users {
		ch <- prometheus.MustNewConstMetric(
			c.userInfoDesc, prometheus.GaugeValue, 1, u.ID, u.Name,
		)
		ch <- prometheus.MustNewConstMetric(
			c.userAccessStateDesc, prometheus.GaugeValue, float64(u.AccessState), u.ID,
		)
		ch <- prometheus.MustNewConstMetric(
			c.userAvailableAtDesc, prometheus.GaugeValue, float64(u.AvailableAt), u.ID,
		)
		for _, bs := range u.Budgets {
			ch <- prometheus.MustNewConstMetric(
				c.userBudgetUsedDesc, prometheus.GaugeValue, bs.UsedSeconds, u.ID, bs.ID,
			)
			ch <- prometheus.MustNewConstMetric(
				c.userBudgetLimitDesc, prometheus.GaugeValue, bs.LimitSeconds, u.ID, bs.ID,
			)
			ch <- prometheus.MustNewConstMetric(
				c.userBudgetAvailDesc, prometheus.GaugeValue, float64(bs.AvailableAt), u.ID, bs.ID,
			)
		}
	}

	c.collectGroups(ch, snap)

	for _, m := range snap.DiscoveredModels {
		v := 0.0
		if snap.ModelMemberEnabled[m] {
			v = 1.0
		}

		ch <- prometheus.MustNewConstMetric(
			c.modelMemberEnabledDesc, prometheus.GaugeValue, v, m,
		)
	}

	c.collectModelLoaded(ch, snap)

	for _, u := range snap.Upstreams {
		rt, ok := snap.UpstreamRuntime[u.ID]
		if !ok || rt.Error != "" {
			continue
		}
		if rt.MemoryUsedBytes != nil {
			ch <- prometheus.MustNewConstMetric(
				c.upstreamMemoryUsedDesc, prometheus.GaugeValue, float64(*rt.MemoryUsedBytes), u.ID,
			)
		}
		if rt.MemoryLimitBytes != nil && *rt.MemoryLimitBytes > 0 {
			ch <- prometheus.MustNewConstMetric(
				c.upstreamMemoryLimitDesc, prometheus.GaugeValue, float64(*rt.MemoryLimitBytes), u.ID,
			)
		}
	}

	for k, count := range snap.ActiveRequests {
		ch <- prometheus.MustNewConstMetric(
			c.activeRequestsDesc, prometheus.GaugeValue, float64(count), k.User, k.Client, k.Model,
		)
	}

	for k, secs := range snap.ActiveSecondsTotal {
		ch <- prometheus.MustNewConstMetric(
			c.activeSecondsTotalDesc, prometheus.CounterValue, secs, k.User, k.Client, k.Model,
		)
	}
}

func holdGauges(hold *policy.AutoReserveHold) (state, until float64) {
	if hold == nil {
		return 0, 0
	}

	return 1, float64(hold.Until.Unix())
}

func (c *Collector) collectGroups(ch chan<- prometheus.Metric, snap policy.Snapshot) {
	for _, g := range snap.Groups {
		state, until := holdGauges(g.AutoReserveHold)
		ch <- prometheus.MustNewConstMetric(c.groupReservationStateDesc, prometheus.GaugeValue, state, g.ID)
		ch <- prometheus.MustNewConstMetric(c.groupReservationUntilDesc, prometheus.GaugeValue, until, g.ID)
		ch <- prometheus.MustNewConstMetric(
			c.groupMaxConcurrentDesc, prometheus.GaugeValue, float64(g.MaxConcurrentRequests), g.ID,
		)
		ch <- prometheus.MustNewConstMetric(
			c.groupActiveRequestsDesc, prometheus.GaugeValue, float64(g.CountedActiveInFlight), g.ID,
		)
		ch <- prometheus.MustNewConstMetric(
			c.groupQueuedRequestsDesc, prometheus.GaugeValue, float64(g.QueuedRequests), g.ID,
		)
		groupAccess := snap.GroupUserAccess[g.ID]
		if len(groupAccess) == 0 {
			continue
		}
		for _, u := range snap.Users {
			st, ok := groupAccess[u.ID]
			if !ok {
				continue
			}
			ch <- prometheus.MustNewConstMetric(
				c.groupUserAccessStateDesc, prometheus.GaugeValue, float64(st), g.ID, u.ID,
			)
		}
	}
}

func (c *Collector) collectModelLoaded(ch chan<- prometheus.Metric, snap policy.Snapshot) {
	if len(snap.UpstreamModelRuntime) == 0 {
		return
	}

	upstreamIDs := make([]string, 0, len(snap.UpstreamModelRuntime))
	for uid := range snap.UpstreamModelRuntime {
		upstreamIDs = append(upstreamIDs, uid)
	}
	slices.Sort(upstreamIDs)

	for _, uid := range upstreamIDs {
		modelsMap := snap.UpstreamModelRuntime[uid]
		modelIDs := make([]string, 0, len(modelsMap))
		for m := range modelsMap {
			modelIDs = append(modelIDs, m)
		}
		slices.Sort(modelIDs)
		for _, m := range modelIDs {
			lv := 0.0
			if modelsMap[m].State == policy.ModelStateLoaded {
				lv = 1.0
			}
			ch <- prometheus.MustNewConstMetric(
				c.modelLoadedDesc, prometheus.GaugeValue, lv, uid, m,
			)
		}
	}
}

func (c *Collector) ensureTokenSeries(user, client, model string) {
	key := policy.ActiveKey{User: user, Client: client, Model: model}

	c.mu.Lock()
	_, ok := c.initedTok[key]
	if !ok {
		c.initedTok[key] = struct{}{}
	}
	c.mu.Unlock()

	if !ok {
		c.inputTokensTotal.WithLabelValues(user, client, model).Add(0)
		c.cacheReadTokens.WithLabelValues(user, client, model).Add(0)
		c.outputTokensTotal.WithLabelValues(user, client, model).Add(0)
	}
}

// RecordAuthRejected increments kapi_auth_rejected_total for a rejected proxy credential.
func (c *Collector) RecordAuthRejected(listener, reason string) {
	c.authRejectedTotal.WithLabelValues(listener, reason).Inc()
}

// RecordStorageError increments kapi_storage_errors_total for a failed activity storage operation.
func (c *Collector) RecordStorageError(op string) {
	c.storageErrorsTotal.WithLabelValues(op).Inc()
}

// Record records one completed or denied inference request from a single normalized Record.
func (c *Collector) Record(rec activity.Record) {
	normModel := c.engine.NormalizeModel(rec.Model)
	if rec.Denied {
		c.deniedRequestsTotal.WithLabelValues(rec.UserID, rec.ClientID, normModel, rec.Reason).Inc()

		return
	}

	c.requestsTotal.WithLabelValues(rec.UserID, rec.ClientID, normModel, rec.Endpoint, strconv.Itoa(rec.Status)).Inc()
	c.requestDurationSecs.WithLabelValues(rec.UserID, rec.ClientID, normModel).Observe(rec.Duration.Seconds())

	if rec.HasUsage {
		c.ensureTokenSeries(rec.UserID, rec.ClientID, normModel)

		if rec.InputTokens > 0 {
			c.inputTokensTotal.WithLabelValues(rec.UserID, rec.ClientID, normModel).Add(float64(rec.InputTokens))
		}

		if rec.CacheReadTokens > 0 {
			c.cacheReadTokens.WithLabelValues(rec.UserID, rec.ClientID, normModel).Add(float64(rec.CacheReadTokens))
		}

		if rec.OutputTokens > 0 {
			c.outputTokensTotal.WithLabelValues(rec.UserID, rec.ClientID, normModel).Add(float64(rec.OutputTokens))
		}
	}

	if rec.Stream {
		if ttftSec := rec.TTFT.Seconds(); ttftSec > 0 {
			c.ttftSeconds.WithLabelValues(rec.UserID, rec.ClientID, normModel).Observe(ttftSec)
		}

		if rec.DecodeSeconds > 0 && rec.OutputTokens > 0 {
			c.decodeSecondsTotal.WithLabelValues(rec.UserID, rec.ClientID, normModel).Add(rec.DecodeSeconds)
			c.streamOutputTokens.WithLabelValues(rec.UserID, rec.ClientID, normModel).Add(float64(rec.OutputTokens))
		}
	}
}
