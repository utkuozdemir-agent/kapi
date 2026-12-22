package demo

import (
	"context"
	"math"
	"math/rand/v2"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/utkuozdemir/kapi/internal/activity"
	"github.com/utkuozdemir/kapi/internal/config"
	"github.com/utkuozdemir/kapi/internal/fakebackend"
	"github.com/utkuozdemir/kapi/internal/metrics"
	"github.com/utkuozdemir/kapi/internal/policy"
)

const (
	demoSeed       = uint64(0x4b415049_2026)
	demoEventCount = 1500
	liveInterval   = 5 * time.Second
)

type demoUser struct {
	id     string
	name   string
	role   config.Role
	weight float64
}

type demoClient struct {
	id   string
	user string
}

type demoModel struct {
	id        string
	kind      activity.Kind
	modelType string
	upstream  string
	endpoint  string
	weight    float64
	tpsMean   float64
	ttftMs    float64
	cacheRate float64
	inMean    float64
	outMean   float64
	stream    bool
}

var demoUsers = []demoUser{
	{id: "alice", name: "Alice", role: config.RoleAdmin, weight: 0.36},
	{id: "bob", name: "Bob", role: config.RoleMember, weight: 0.24},
	{id: "carol", name: "Carol", role: config.RoleMember, weight: 0.18},
	{id: "david", name: "David", role: config.RoleMember, weight: 0.13},
	{id: "elena", name: "Elena", role: config.RoleMember, weight: 0.09},
}

var demoClients = []demoClient{
	{id: "alice_cli", user: "alice"},
	{id: "alice_chat", user: "alice"},
	{id: "bob_editor", user: "bob"},
	{id: "bob_chat", user: "bob"},
	{id: "carol_cli", user: "carol"},
	{id: "david_webui", user: "david"},
	{id: "elena_bot", user: "elena"},
}

var demoModels = []demoModel{
	{
		id: "qwen-coder-32b", kind: activity.KindChat, modelType: "vlm", upstream: "default",
		endpoint: "/v1/chat/completions", weight: 0.30, tpsMean: 54, ttftMs: 240,
		cacheRate: 0.72, inMean: 6200, outMean: 520, stream: true,
	},
	{
		id: "llama-70b-instruct", kind: activity.KindChat, modelType: "llm", upstream: "default",
		endpoint: "/v1/chat/completions", weight: 0.22, tpsMean: 28, ttftMs: 420,
		cacheRate: 0.58, inMean: 4100, outMean: 440, stream: true,
	},
	{
		id: "gemma-27b-fast", kind: activity.KindChat, modelType: "vlm", upstream: "default",
		endpoint: "/v1/responses", weight: 0.16, tpsMean: 76, ttftMs: 140,
		cacheRate: 0.64, inMean: 2400, outMean: 310, stream: true,
	},
	{
		id: "embed-large-v3", kind: activity.KindEmbedding, modelType: "embedding", upstream: "default",
		endpoint: "/v1/embeddings", weight: 0.10, ttftMs: 0,
		cacheRate: 0.0, inMean: 640, outMean: 0, stream: false,
	},
	{
		id: "rerank-multilingual", kind: activity.KindRerank, modelType: "reranker", upstream: "default",
		endpoint: "/v1/rerank", weight: 0.06, ttftMs: 0,
		cacheRate: 0.0, inMean: 1200, outMean: 0, stream: false,
	},
	{
		id: "whisper-large-v3", kind: activity.KindAudio, modelType: "audio_stt", upstream: "default",
		endpoint: "/v1/audio/transcriptions", weight: 0.05, ttftMs: 0,
		cacheRate: 0.0, inMean: 0, outMean: 0, stream: false,
	},
	{
		id: "decision-mini-v1", kind: activity.KindDecision, modelType: "decision", upstream: "default",
		endpoint: "/v1/systemone", weight: 0.05, ttftMs: 0,
		cacheRate: 0.0, inMean: 920, outMean: 0, stream: false,
	},
	{
		id: "image-turbo-v2", kind: activity.KindImage, modelType: "image", upstream: "images",
		endpoint: "/v1/images/generations", weight: 0.06, ttftMs: 0,
		cacheRate: 0.0, inMean: 0, outMean: 0, stream: false,
	},
}

var denialReasons = []struct {
	reason string
	weight float64
}{
	{reason: "server_busy", weight: 0.60},
	{reason: "exclusive", weight: 0.24},
	{reason: "model_disabled", weight: 0.10},
	{reason: "paused", weight: 0.06},
}

const gib = int64(1024 * 1024 * 1024)

const demoMemoryLimit = 112 * gib

// demoChatModels are the models of the live requests. The first two do not fit into memory together.
var demoChatModels = []struct {
	model    string
	memory   int64
	userID   string
	clientID string
}{
	{model: "qwen-coder-32b", memory: 384 * gib / 10, userID: "alice", clientID: "alice_chat"},
	{model: "llama-70b-instruct", memory: 71 * gib, userID: "bob", clientID: "bob_chat"},
	{model: "gemma-27b-fast", memory: 17 * gib, userID: "carol", clientID: "carol_cli"},
}

// MockUpstreams hosts local in-process mock OpenAI-compatible servers for --demo mode.
type MockUpstreams struct {
	Primary *fakebackend.Server
	Images  *fakebackend.Server
}

// Close shuts down the mock upstream HTTP servers.
func (m *MockUpstreams) Close() {
	if m == nil {
		return
	}
	if m.Primary != nil {
		m.Primary.Close()
	}
	if m.Images != nil {
		m.Images.Close()
	}
}

// StartMockUpstreams launches in-process mock upstream servers advertising all demo models.
func StartMockUpstreams() *MockUpstreams {
	primaryModels := make([]fakebackend.Model, 0, len(demoModels))
	imageModels := make([]fakebackend.Model, 0, 1)
	for _, m := range demoModels {
		var maxLen int
		switch m.id {
		case "qwen-coder-32b":
			maxLen = 262144
		case "llama-70b-instruct", "gemma-27b-fast":
			maxLen = 131072
		case "embed-large-v3":
			maxLen = 32768
		}
		entry := fakebackend.Model{
			ID:          m.id,
			ModelType:   m.modelType,
			MaxModelLen: maxLen,
			LoadState:   "unloaded",
		}
		if m.upstream == "images" {
			imageModels = append(imageModels, entry)
		} else {
			primaryModels = append(primaryModels, entry)
		}
	}

	primary := fakebackend.New(fakebackend.Config{
		Type:             "omlx",
		MemoryLimitBytes: demoMemoryLimit,
		Models:           primaryModels,
	})
	images := fakebackend.New(fakebackend.Config{
		Type:   "generic",
		Models: imageModels,
	})

	loadDemoModel(primary, 0)
	loadDemoModel(primary, 2)

	return &MockUpstreams{
		Primary: primary,
		Images:  images,
	}
}

// loadDemoModel loads a model of demoChatModels. The first two replace each other.
func loadDemoModel(primary *fakebackend.Server, idx int) {
	if primary == nil {
		return
	}
	m := demoChatModels[idx]
	primary.SetModelState(m.model, "loaded", m.memory)
	if idx < 2 {
		primary.SetModelState(demoChatModels[1-idx].model, "unloaded", 0)
		primary.SetMemory(m.memory+demoChatModels[2].memory, demoMemoryLimit)
	}
}

// BuildConfig creates a self-contained in-memory config wired to the provided mock upstreams.
func BuildConfig(proxyListen, adminListen string, mocks *MockUpstreams) config.Config {
	cfg := config.Default()
	cfg.ProxyListen = proxyListen
	cfg.AdminListen = adminListen
	cfg.StateFile = ""
	cfg.Storage = config.StorageConfig{
		Path:      ":memory:",
		Retention: 30 * 24 * time.Hour,
	}
	cfg.Upstream = config.UpstreamConfig{
		Name:                  "demo-workstation",
		Type:                  "omlx",
		URL:                   mocks.Primary.URL,
		InjectStreamUsage:     true,
		MaxConcurrentRequests: 8,
		QueueTimeout:          cfg.Upstream.QueueTimeout,
		RetryOnStatus:         cfg.Upstream.RetryOnStatus,
		HeaderTimeout:         2 * time.Minute,
		StreamWriteTimeout:    5 * time.Minute,
		MaxBodyBytes:          32 << 20,
	}
	cfg.Upstreams = map[string]config.NamedUpstreamConfig{
		"images": {
			Name:             "demo-images",
			Type:             "generic",
			URL:              mocks.Images.URL,
			DefaultModelKind: "image",
		},
	}
	cfg.Policy.DefaultMemberAccess = config.MemberAccessAllow
	cfg.Policy.MaxUserAPIKeys = 5
	cfg.MCP.Mode = config.MCPModeReadWrite
	cfg.Policy.Budgets = map[string]config.BudgetConfig{
		"session": {
			Window:        5 * time.Hour,
			MaxActiveTime: 5 * time.Minute,
		},
		"weekly": {
			Window:        7 * 24 * time.Hour,
			MaxActiveTime: 30 * time.Minute,
		},
	}
	proxyAddr := proxyListen
	if strings.HasPrefix(proxyAddr, ":") {
		proxyAddr = "127.0.0.1" + proxyAddr
	}
	cfg.UI = config.UIConfig{
		ProxyURL: "http://" + proxyAddr + "/v1",
	}
	cfg.Users = map[string]config.UserConfig{}
	for _, u := range demoUsers {
		cfg.Users[u.id] = config.UserConfig{
			Name: u.name,
			Role: u.role,
		}
	}
	cfg.Clients = map[string]config.ClientConfig{}
	seenPrimary := map[string]bool{}
	for i, c := range demoClients {
		identity := ""
		if !seenPrimary[c.user] {
			seenPrimary[c.user] = true
			identity = c.user + "@demo.local"
		}
		cfg.Clients[c.id] = config.ClientConfig{
			User:     c.user,
			Key:      "sk-demo-" + c.id + "-" + string(rune('a'+i)),
			Identity: identity,
		}
	}
	cfg.Models = map[string]config.ModelConfig{
		"qwen-coder-32b": {
			Tags: []string{"coding", "fast"},
			Scores: config.ModelScores{
				Overall: new(84),
				Coding:  new(91),
				General: new(79),
				Source:  "Demo benchmark",
			},
			MaxOutputTokens: new(32768),
			Capabilities:    config.ModelCapabilities{Tools: new(true), Reasoning: new(true), Vision: new(true)},
		},
		"llama-70b-instruct": {
			Tags: []string{"reasoning", "general"},
			Scores: config.ModelScores{
				Overall: new(88),
				Coding:  new(85),
				General: new(90),
				Source:  "Demo benchmark",
			},
			MaxOutputTokens: new(32768),
			Capabilities:    config.ModelCapabilities{Tools: new(true), Reasoning: new(true)},
		},
		"gemma-27b-fast": {
			Tags: []string{"fast", "vision"},
			Scores: config.ModelScores{
				Overall: new(76),
				Coding:  new(74),
				General: new(78),
				Source:  "Demo benchmark",
			},
			MaxOutputTokens: new(32768),
			Capabilities:    config.ModelCapabilities{Tools: new(true), Reasoning: new(true), Vision: new(true)},
		},
		"embed-large-v3":      {Kind: "embedding", Tags: []string{"rag"}},
		"rerank-multilingual": {Kind: "rerank", Tags: []string{"search"}},
		"whisper-large-v3":    {Kind: "audio", Tags: []string{"stt"}},
		"decision-mini-v1":    {Kind: "decision", Tags: []string{"policy"}},
		"image-turbo-v2":      {Kind: "image", Tags: []string{"turbo"}},
	}
	for _, m := range demoChatModels {
		mc := cfg.Models[m.model]
		mc.Memory = config.ByteSize(m.memory)
		cfg.Models[m.model] = mc
	}

	return cfg
}

// Seed populates deterministic 30-day request history and sample model access overrides.
func Seed(store *activity.Store, engine *policy.Engine, now time.Time) {
	if engine != nil {
		discovered := make([]policy.DiscoveredModel, 0, len(demoModels))
		for _, m := range demoModels {
			var maxLen int
			switch m.id {
			case "qwen-coder-32b":
				maxLen = 262144
			case "llama-70b-instruct", "gemma-27b-fast":
				maxLen = 131072
			case "embed-large-v3":
				maxLen = 32768
			}
			discovered = append(discovered, policy.DiscoveredModel{
				ID:            m.id,
				Kind:          string(m.kind),
				Upstream:      m.upstream,
				ContextWindow: maxLen,
			})
		}
		engine.UpdateDiscoveredModelsWithMeta(discovered)
		_ = engine.SetModelMemberEnabled("decision-mini-v1", false)
		_ = engine.SetUserModelAccessBatch([]policy.UserModelAccessRule{
			{User: "bob", Model: "decision-mini-v1", Access: policy.ModelAccessAllow},
			{User: "elena", Model: "llama-70b-instruct", Access: policy.ModelAccessDeny},
		})
	}

	rng := rand.New(rand.NewPCG(demoSeed, 1)) //nolint:gosec // deterministic synthetic demo data
	start := now.Add(-30 * 24 * time.Hour)

	events := make([]activity.Record, demoEventCount)
	for i := range demoEventCount {
		at := sampleDiurnalTime(rng, start, now)
		events[i] = synthesizeEvent(rng, at)
	}
	slices.SortFunc(events, func(a, b activity.Record) int {
		return a.At.Compare(b.At)
	})
	for i, rec := range events {
		store.Record(rec)
		if (i+1)%250 == 0 {
			store.Flush()
		}
	}
	store.Flush()
}

// StartTrafficLoop emits one synthetic request every few seconds so Live Activity, Usage, budgets,
// and fake backend model residency stay dynamic.
func StartTrafficLoop(
	ctx context.Context,
	store *activity.Store,
	engine *policy.Engine,
	col *metrics.Collector,
	primary *fakebackend.Server,
) {
	go func() {
		rng := rand.New(rand.NewPCG(demoSeed, uint64(time.Now().UnixNano()))) //nolint:gosec // demo PRNG seed
		ticker := time.NewTicker(liveInterval)
		defer ticker.Stop()

		ticks := 0
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-ticker.C:
				ticks++
				rec := applyDemoBudgetDenial(engine, synthesizeEvent(rng, now.UTC()))
				rec = store.Record(rec)
				if engine != nil && !rec.Denied && rec.Duration > 0 {
					engine.RecordBudgetUsage(rec.UserID, rec.At, rec.Duration)
				}
				if col != nil {
					col.Record(rec)
				}
				if engine != nil && ticks%2 == 1 {
					go simulateLiveStream(ctx, engine, primary, ticks/2%len(demoChatModels), rng.Uint64())
				}
			}
		}
	}()
}

func simulateLiveStream(
	ctx context.Context,
	engine *policy.Engine,
	primary *fakebackend.Server,
	idx int,
	seed uint64,
) {
	rng := rand.New(rand.NewPCG(seed, demoSeed)) //nolint:gosec // demo PRNG seed
	pick := demoChatModels[idx]
	reqCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	dec, lease := engine.AdmitWait(reqCtx, pick.userID, pick.clientID, pick.model, cancel, policy.AdmitOptions{})
	if !dec.Allowed || lease == nil {
		return
	}
	defer lease.Release()

	loadDemoModel(primary, idx)

	// A short prefill, then chunks for about 25s unless canceled.
	select {
	case <-reqCtx.Done():
		return
	case <-time.After(450 * time.Millisecond):
	}
	firstTok := time.Now().UTC()
	var toks int64
	step := time.NewTicker(350 * time.Millisecond)
	defer step.Stop()
	for range 72 {
		select {
		case <-reqCtx.Done():
			return
		case <-step.C:
			toks += int64(14 + rng.IntN(16))
			lease.UpdateStreamProgress(firstTok, toks)
		}
	}
}

func applyDemoBudgetDenial(engine *policy.Engine, rec activity.Record) activity.Record {
	if engine == nil || rec.Denied {
		return rec
	}
	st := engine.StatusForUser(rec.UserID, rec.ClientID)
	for _, b := range st.Budgets {
		if !b.Exhausted {
			continue
		}
		rec.Status = http.StatusTooManyRequests
		rec.Denied = true
		rec.Reason = "budget_exceeded"
		rec.Duration = 0
		rec.TTFT = 0
		rec.DecodeSeconds = 0
		rec.HasUsage = false
		rec.InputTokens = 0
		rec.CacheReadTokens = 0
		rec.OutputTokens = 0

		break
	}

	return rec
}

func sampleDiurnalTime(rng *rand.Rand, start, end time.Time) time.Time {
	span := end.Sub(start)
	for {
		// Exponent > 1 biases toward recent days so 24h and 7d views and demo budgets feel alive.
		u := math.Pow(rng.Float64(), 1.4)
		ts := end.Add(-time.Duration(u * float64(span)))
		hour := float64(ts.Hour())
		// Smooth diurnal activity curve peaking around 15:00 local-ish UTC.
		prob := 0.25 + 0.75*math.Pow(math.Sin(math.Pi*math.Mod(hour+20, 24)/24.0), 2)
		if rng.Float64() <= prob {
			return ts.UTC()
		}
	}
}

func synthesizeEvent(rng *rand.Rand, at time.Time) activity.Record {
	u := pickUser(rng)
	c := pickClientForUser(rng, u.id)
	m := pickModel(rng)

	// ~5% policy denials.
	if rng.Float64() < 0.055 {
		reason := pickDenialReason(rng)
		holder := "Alice"
		if u.name == "Alice" {
			holder = "Bob"
		}
		var detail string
		switch reason {
		case "exclusive":
			detail = "Server is used exclusively by " + holder
		case "paused":
			detail = "Your access is paused"
		case "server_busy":
			detail = "Server is at capacity, retry in 8s"
		case "model_disabled":
			detail = "Model \"" + m.id + "\" is not enabled for your account"
		case "budget_exceeded":
			detail = "5h budget exhausted, available again in 12m"
		}
		return activity.Record{
			At:           at,
			Upstream:     m.upstream,
			Listener:     activity.ListenerProxy,
			UserID:       u.id,
			UserName:     u.name,
			ClientID:     c.id,
			Model:        m.id,
			Endpoint:     m.endpoint,
			Kind:         m.kind,
			Stream:       false,
			Status:       http.StatusServiceUnavailable,
			Denied:       true,
			Reason:       reason,
			ReasonDetail: detail,
		}
	}

	status := http.StatusOK
	reason := ""
	if rng.Float64() < 0.015 {
		status = http.StatusBadGateway
		reason = "upstream_error"
	}

	inTok := int64(0)
	cacheTok := int64(0)
	outTok := int64(0)
	ttft := time.Duration(0)
	decodeSec := 0.0
	var dur time.Duration

	if m.inMean > 0 {
		inTok = max(int64(40), int64(m.inMean*(0.35+rng.Float64()*1.5)))
		if m.cacheRate > 0 && rng.Float64() < 0.85 {
			ratio := max(0.0, min(0.95, m.cacheRate+(rng.Float64()-0.5)*0.3))
			cacheTok = int64(float64(inTok) * ratio)
		}
	}

	if m.outMean > 0 {
		outTok = max(int64(20), int64(m.outMean*(0.25+rng.Float64()*1.8)))
	}

	runtimeState := "loaded"
	if m.stream && m.tpsMean > 0 {
		// ~15% cold starts with noticeable extra load TTFT so warm vs cold comparisons are realistic.
		cold := rng.Float64() < 0.15
		ttftMs := m.ttftMs * (0.55 + rng.Float64()*1.4)
		if cold {
			runtimeState = "unloaded"
			ttftMs += 2400 + rng.Float64()*5200
		}
		ttft = time.Duration(ttftMs * float64(time.Millisecond))
		tps := m.tpsMean * (0.78 + rng.Float64()*0.44)
		decodeSec = float64(outTok) / tps
		dur = ttft + time.Duration(decodeSec*float64(time.Second))
	} else {
		if m.upstream == "images" {
			runtimeState = ""
		} else if rng.Float64() < 0.3 {
			runtimeState = "unloaded"
		}
		switch m.kind {
		case activity.KindImage:
			dur = time.Duration((2.8 + rng.Float64()*5.5) * float64(time.Second))
		case activity.KindAudio:
			dur = time.Duration((0.4 + rng.Float64()*2.6) * float64(time.Second))
		case activity.KindRerank, activity.KindDecision:
			dur = time.Duration((0.12 + rng.Float64()*0.6) * float64(time.Second))
		case activity.KindChat, activity.KindEmbedding:
			dur = time.Duration((0.06 + rng.Float64()*0.3) * float64(time.Second))
		default:
			dur = time.Duration((0.06 + rng.Float64()*0.3) * float64(time.Second))
		}
	}

	return activity.Record{
		At:              at,
		Upstream:        m.upstream,
		Listener:        activity.ListenerProxy,
		UserID:          u.id,
		UserName:        u.name,
		ClientID:        c.id,
		Model:           m.id,
		Endpoint:        m.endpoint,
		Kind:            m.kind,
		Stream:          m.stream,
		Status:          status,
		Denied:          false,
		Reason:          reason,
		RuntimeState:    runtimeState,
		Duration:        dur,
		TTFT:            ttft,
		DecodeSeconds:   decodeSec,
		HasUsage:        inTok > 0 || outTok > 0,
		InputTokens:     inTok,
		CacheReadTokens: cacheTok,
		OutputTokens:    outTok,
	}
}

func pickUser(rng *rand.Rand) demoUser {
	r := rng.Float64()
	acc := 0.0
	for _, u := range demoUsers {
		acc += u.weight
		if r <= acc {
			return u
		}
	}
	return demoUsers[0]
}

func pickClientForUser(rng *rand.Rand, userID string) demoClient {
	var list []demoClient
	for _, c := range demoClients {
		if c.user == userID {
			list = append(list, c)
		}
	}
	return list[rng.IntN(len(list))]
}

func pickModel(rng *rand.Rand) demoModel {
	r := rng.Float64()
	acc := 0.0
	for _, m := range demoModels {
		acc += m.weight
		if r <= acc {
			return m
		}
	}
	return demoModels[0]
}

func pickDenialReason(rng *rand.Rand) string {
	r := rng.Float64()
	acc := 0.0
	for _, d := range denialReasons {
		acc += d.weight
		if r <= acc {
			return d.reason
		}
	}
	return denialReasons[0].reason
}
