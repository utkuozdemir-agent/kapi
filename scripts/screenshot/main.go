package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/utkuozdemir/kapi/internal/activity"
	"github.com/utkuozdemir/kapi/internal/admin"
	"github.com/utkuozdemir/kapi/internal/config"
	"github.com/utkuozdemir/kapi/internal/policy"
)

const chromeTimeout = 30 * time.Second

func main() {
	outPath := flag.String("out", "docs/screenshots/admin-ui.png", "Output PNG file path")
	width := flag.Int("width", 1280, "Viewport width in CSS pixels")
	height := flag.Int("height", 920, "Viewport height in CSS pixels")
	flag.Parse()

	if err := run(*outPath, *width, *height); err != nil {
		fmt.Fprintf(os.Stderr, "screenshot: %v\n", err)
		os.Exit(1)
	}
}

func buildDemoConfig() config.Config {
	cfg := config.Default()
	cfg.Upstream.Name = "local-studio"
	cfg.Upstream.Type = "omlx"
	cfg.Upstream.URL = "http://upstream.example.com:8000"
	cfg.UI.DashboardURL = "https://grafana.example.com/d/kapi"
	cfg.UI.ProxyURL = "https://kapi.example.com/v1"
	cfg.Users = map[string]config.UserConfig{
		"alice": {Name: "Alice", Role: config.RoleAdmin},
		"bob":   {Name: "Bob", Role: config.RoleMember},
		"carol": {Name: "Carol", Role: config.RoleMember},
		"dan":   {Name: "Dan", Role: config.RoleMember},
	}
	cfg.Clients = map[string]config.ClientConfig{
		"alice_cli":   {User: "alice", Key: "sk-demo-alice-cli", AutoReserve: true},
		"alice_webui": {User: "alice", Key: "sk-demo-alice-web"},
		"bob_cli":     {User: "bob", Key: "sk-demo-bob", AutoReserve: true},
		"carol_cli":   {User: "carol", Key: "sk-demo-carol"},
		"dan_cli":     {User: "dan", Key: "sk-demo-dan"},
	}
	cfg.Models = map[string]config.ModelConfig{
		"Qwen/Qwen3-32B": {
			Tags: []string{"coding", "128k"},
			Scores: config.ModelScores{
				Overall: new(84),
				Coding:  new(86),
				General: new(82),
				Source:  "Example Benchmark",
			},
		},
		"deepseek-ai/DeepSeek-R1-Distill-32B": {
			Tags: []string{"reasoning"},
			Scores: config.ModelScores{
				Overall: new(88),
				Coding:  new(90),
				General: new(85),
				Source:  "Example Benchmark",
			},
		},
		"meta-llama/Llama-3.3-8B-Instruct": {
			Tags: []string{"fast"},
			Scores: config.ModelScores{
				Overall: new(68),
				Coding:  new(64),
				General: new(71),
				Source:  "Example Benchmark",
			},
		},
	}

	return cfg
}

func seedDemoState(eng *policy.Engine, store *activity.Store, now time.Time) (*policy.Lease, error) {
	models := []string{
		"Qwen/Qwen3-32B",
		"deepseek-ai/DeepSeek-R1-Distill-32B",
		"meta-llama/Llama-3.3-8B-Instruct",
	}
	eng.UpdateDiscoveredModels(models)
	eng.RecordUpstreamHealth(true, len(models), "")

	if err := eng.SetModelMemberEnabled("Qwen/Qwen3-32B", true); err != nil {
		return nil, err
	}

	if err := eng.SetModelMemberEnabled("meta-llama/Llama-3.3-8B-Instruct", true); err != nil {
		return nil, err
	}

	if err := eng.SetUserAutoReserveCooldown("alice", 20*time.Minute); err != nil {
		return nil, err
	}

	if err := eng.SetUserPauseWithReason("carol", 2*time.Hour, "2h", "nightly batch finished"); err != nil {
		return nil, err
	}

	events := []activity.Record{
		{
			At:           now.Add(-14 * time.Minute),
			UserID:       "bob",
			UserName:     "Bob",
			ClientID:     "bob_cli",
			Model:        "Qwen/Qwen3-32B",
			Status:       http.StatusOK,
			Duration:     4200 * time.Millisecond,
			InputTokens:  3420,
			OutputTokens: 610,
		},
		{
			At:           now.Add(-9 * time.Minute),
			UserID:       "dan",
			UserName:     "Dan",
			ClientID:     "dan_cli",
			Model:        "meta-llama/Llama-3.3-8B-Instruct",
			Status:       http.StatusOK,
			Duration:     890 * time.Millisecond,
			InputTokens:  920,
			OutputTokens: 245,
		},
		{
			At:       now.Add(-6 * time.Minute),
			UserID:   "carol",
			UserName: "Carol",
			ClientID: "carol_cli",
			Model:    "Qwen/Qwen3-32B",
			Status:   http.StatusServiceUnavailable,
			Denied:   true,
			Reason:   "paused",
		},
		{
			At:           now.Add(-3 * time.Minute),
			UserID:       "alice",
			UserName:     "Alice",
			ClientID:     "alice_cli",
			Model:        "deepseek-ai/DeepSeek-R1-Distill-32B",
			Status:       http.StatusOK,
			Duration:     11400 * time.Millisecond,
			InputTokens:  8150,
			OutputTokens: 1940,
		},
		{
			At:       now.Add(-45 * time.Second),
			UserID:   "bob",
			UserName: "Bob",
			ClientID: "bob_cli",
			Model:    "Qwen/Qwen3-32B",
			Status:   http.StatusServiceUnavailable,
			Denied:   true,
			Reason:   "auto_reserve",
		},
		{
			At:           now.Add(-18 * time.Second),
			UserID:       "alice",
			UserName:     "Alice",
			ClientID:     "alice_cli",
			Model:        "Qwen/Qwen3-32B",
			Status:       http.StatusOK,
			Duration:     3100 * time.Millisecond,
			InputTokens:  4820,
			OutputTokens: 780,
		},
	}
	for _, ev := range events {
		store.Record(ev)
		eng.RecordSessionStats(ev.UserID, ev.Model, ev.At, ev.Denied, ev.InputTokens+ev.OutputTokens)
	}

	dec, lease := eng.Admit("alice", "alice_cli", "Qwen/Qwen3-32B", func() {})
	if !dec.Allowed {
		return nil, fmt.Errorf("expected demo active request to be admitted, got %d (%s)", dec.HTTPStatus, dec.Reason)
	}

	return lease, nil
}

func findChrome() (string, error) {
	if envBin := os.Getenv("CHROME_BIN"); envBin != "" {
		return envBin, nil
	}

	candidates := []string{
		"google-chrome",
		"google-chrome-stable",
		"chromium",
		"chromium-browser",
		"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
		"/Applications/Chromium.app/Contents/MacOS/Chromium",
	}
	for _, c := range candidates {
		if path, err := exec.LookPath(c); err == nil {
			return path, nil
		}
	}

	return "", errors.New("no Chrome or Chromium binary found (set CHROME_BIN to override)")
}

func run(outPath string, width, height int) error {
	time.Local = time.UTC

	chromeBin, err := findChrome()
	if err != nil {
		return err
	}

	absOut, err := filepath.Abs(outPath)
	if err != nil {
		return fmt.Errorf("resolve output path: %w", err)
	}

	if err := os.MkdirAll(filepath.Dir(absOut), 0o755); err != nil {
		return fmt.Errorf("create output directory: %w", err)
	}

	clock := time.Date(2026, 6, 15, 14, 0, 0, 0, time.UTC)
	cfg := buildDemoConfig()

	eng, err := policy.New(cfg, "", func() time.Time { return clock })
	if err != nil {
		return fmt.Errorf("init policy engine: %w", err)
	}

	actStore := activity.NewStore(cfg.Policy.ActivityBufferSize, func() time.Time { return clock })

	lease, err := seedDemoState(eng, actStore, clock)
	if err != nil {
		return fmt.Errorf("seed demo state: %w", err)
	}
	defer lease.Release()

	clock = clock.Add(12 * time.Second)

	adminSrv, err := admin.New(eng, nil, nil, actStore, slog.New(slog.DiscardHandler))
	if err != nil {
		return fmt.Errorf("init admin: %w", err)
	}

	adminSrv.SetMeta(admin.Meta{
		Version:      "v0.5.0",
		UpstreamName: cfg.Upstream.Name,
		UpstreamType: cfg.Upstream.Type,
		UpstreamURL:  cfg.Upstream.URL,
		DashboardURL: cfg.UI.DashboardURL,
		ProxyURL:     cfg.UI.ProxyURL,
		Models:       cfg.Models,
		Config:       &cfg,
	})

	adminTS := httptest.NewServer(adminSrv.Handler())
	defer adminTS.Close()

	ctx, cancel := context.WithTimeout(context.Background(), chromeTimeout)
	defer cancel()

	cmd := exec.CommandContext(
		ctx,
		chromeBin,
		"--headless=new",
		"--disable-gpu",
		"--no-sandbox",
		"--force-dark-mode",
		"--hide-scrollbars",
		"--force-device-scale-factor=2",
		fmt.Sprintf("--window-size=%d,%d", width, height),
		"--default-background-color=0d1117",
		"--virtual-time-budget=3000",
		"--screenshot="+absOut,
		adminTS.URL+"/",
	)
	if output, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("chrome screenshot failed: %w\n%s", err, string(output))
	}

	return nil
}
