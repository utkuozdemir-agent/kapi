package metrics_test

import (
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/utkuozdemir/kapi/internal/config"
	"github.com/utkuozdemir/kapi/internal/metrics"
	"github.com/utkuozdemir/kapi/internal/policy"
)

func TestMetricsSingleGroupEmitsGroupGauges(t *testing.T) {
	cfg := config.Config{
		Upstream: config.UpstreamConfig{URL: "http://127.0.0.1:8000", MaxConcurrentRequests: 2},
		Users:    map[string]config.UserConfig{"alice": {Name: "Alice", Role: config.RoleAdmin}},
		Clients:  map[string]config.ClientConfig{"a": {User: "alice", Key: "k"}},
	}
	eng, err := policy.New(cfg, "", time.Now)
	if err != nil {
		t.Fatalf("policy.New: %v", err)
	}
	reg := prometheus.NewRegistry()
	metrics.New(eng, reg)

	mfs, err := reg.Gather()
	if err != nil {
		t.Fatalf("gather: %v", err)
	}
	found := make(map[string]bool)
	for _, mf := range mfs {
		found[mf.GetName()] = true
	}
	for _, want := range []string{
		"kapi_group_reservation_state",
		"kapi_group_reservation_until_timestamp_seconds",
		"kapi_group_max_concurrent_requests",
		"kapi_group_active_requests",
		"kapi_group_user_access_state",
	} {
		if !found[want] {
			t.Fatalf("expected group metric %s in single-group mode", want)
		}
	}
}

func TestMetricsMultiGroupAndDuplicateModelLoaded(t *testing.T) {
	cfg := config.Config{
		Groups: map[string]config.GroupConfig{
			"host_a": {Name: "Host A", MaxConcurrentRequests: new(2), AutoReserve: new(true)},
			"host_b": {Name: "Host B", MaxConcurrentRequests: new(4), AutoReserve: new(true)},
		},
		Upstreams: map[string]config.NamedUpstreamConfig{
			"up_a": {Name: "A", URL: "http://127.0.0.1:8001", Group: "host_a"},
			"up_b": {Name: "B", URL: "http://127.0.0.1:8002", Group: "host_b"},
		},
		Users:   map[string]config.UserConfig{"alice": {Name: "Alice", Role: config.RoleAdmin}},
		Clients: map[string]config.ClientConfig{"a": {User: "alice", Key: "k"}},
	}
	eng, err := policy.New(cfg, "", time.Now)
	if err != nil {
		t.Fatalf("policy.New: %v", err)
	}
	eng.UpdateDiscoveredModelsWithRoutes(
		[]policy.DiscoveredModel{{ID: "shared-llm", Kind: "chat", Upstream: "up_a"}},
		map[string][]string{"shared-llm": {"up_a", "up_b"}},
	)
	eng.RecordUpstreamRuntime("up_a", policy.UpstreamRuntime{
		Models: map[string]policy.ModelRuntime{"shared-llm": {State: policy.ModelStateLoaded}},
	})
	eng.RecordUpstreamRuntime("up_b", policy.UpstreamRuntime{
		Models: map[string]policy.ModelRuntime{"shared-llm": {State: policy.ModelStateUnloaded}},
	})

	reg := prometheus.NewRegistry()
	metrics.New(eng, reg)

	mfs, err := reg.Gather()
	if err != nil {
		t.Fatalf("gather: %v", err)
	}

	found := make(map[string]int)
	for _, mf := range mfs {
		found[mf.GetName()] = len(mf.GetMetric())
	}

	for _, name := range []string{
		"kapi_group_reservation_state",
		"kapi_group_reservation_until_timestamp_seconds",
		"kapi_group_max_concurrent_requests",
		"kapi_group_active_requests",
		"kapi_group_user_access_state",
	} {
		if found[name] != 2 {
			t.Fatalf("expected 2 series for %s, got %d", name, found[name])
		}
	}
	if found["kapi_model_loaded"] != 2 {
		t.Fatalf("expected 2 kapi_model_loaded series for duplicate model, got %d", found["kapi_model_loaded"])
	}
}
