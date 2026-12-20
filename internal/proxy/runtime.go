package proxy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strings"
	"time"

	"github.com/utkuozdemir/kapi/internal/policy"
)

const (
	runtimePollInterval = 10 * time.Second
	runtimePollTimeout  = 5 * time.Second
)

func runtimeEndpointPath(upType string) string {
	switch upType {
	case "omlx":
		return "/v1/models/status"
	case "ollama":
		return "/api/ps"
	case "lmstudio":
		return "/api/v0/models"
	default:
		return ""
	}
}

// StartRuntimePolling launches one independent background ticker per upstream whose type
// supports read-only runtime telemetry (omlx, ollama, lmstudio). Each goroutine polls once
// immediately and then on runtimePollInterval until ctx is canceled.
func (s *Server) StartRuntimePolling(ctx context.Context) {
	for _, target := range s.upstreams {
		if runtimeEndpointPath(target.upType) == "" {
			continue
		}
		go s.runRuntimePollLoop(ctx, target)
	}
}

func (s *Server) runRuntimePollLoop(ctx context.Context, target *upstreamTarget) {
	lastErr := s.pollRuntimeOnce(ctx, target, "")

	ticker := time.NewTicker(runtimePollInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			lastErr = s.pollRuntimeOnce(ctx, target, lastErr)
		}
	}
}

func (s *Server) pollRuntimeOnce(ctx context.Context, target *upstreamTarget, lastErr string) string {
	rt, err := pollUpstreamRuntime(ctx, target)
	if ctx.Err() != nil {
		return lastErr
	}
	if err != nil {
		msg := sanitizeTransportError(err).Error()
		if msg != lastErr {
			s.logger.Warn(
				"runtime telemetry poll failed",
				"upstream",
				target.id,
				"type",
				target.upType,
				"error",
				msg,
			)
		}
		s.engine.RecordUpstreamRuntimeError(target.id, msg)

		return msg
	}
	if lastErr != "" {
		s.logger.Info("runtime telemetry poll recovered", "upstream", target.id, "type", target.upType)
	}
	s.engine.RecordUpstreamRuntime(target.id, rt)

	return ""
}

func pollUpstreamRuntime(ctx context.Context, target *upstreamTarget) (policy.UpstreamRuntime, error) {
	path := runtimeEndpointPath(target.upType)
	if path == "" {
		return policy.UpstreamRuntime{}, nil
	}

	pollCtx, cancel := context.WithTimeout(ctx, runtimePollTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(pollCtx, http.MethodGet, target.url.String()+path, nil)
	if err != nil {
		return policy.UpstreamRuntime{}, err
	}
	if target.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+target.apiKey)
	}

	resp, err := target.httpClient.Do(req)
	if err != nil {
		return policy.UpstreamRuntime{}, err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return policy.UpstreamRuntime{}, fmt.Errorf("upstream %s returned HTTP %d", path, resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, modelsMaxBodyBytes))
	if err != nil {
		return policy.UpstreamRuntime{}, err
	}

	switch target.upType {
	case "omlx":
		return parseOMLXStatus(body)
	case "ollama":
		return parseOllamaPS(body)
	case "lmstudio":
		return parseLMStudioModels(body)
	default:
		return policy.UpstreamRuntime{}, nil
	}
}

func parseOMLXStatus(body []byte) (policy.UpstreamRuntime, error) {
	var payload struct {
		FinalCeiling       *int64 `json:"final_ceiling"`
		CurrentModelMemory *int64 `json:"current_model_memory"`
		Models             []struct {
			ID         string `json:"id"`
			ModelAlias string `json:"model_alias"`
			Loaded     *bool  `json:"loaded"`
			IsLoading  bool   `json:"is_loading"`
			ActualSize *int64 `json:"actual_size"`
		} `json:"models"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return policy.UpstreamRuntime{}, fmt.Errorf("decode omlx status: %w", err)
	}

	rt := policy.UpstreamRuntime{
		Models: make(map[string]policy.ModelRuntime, len(payload.Models)),
	}
	if payload.CurrentModelMemory != nil && *payload.CurrentModelMemory >= 0 {
		v := *payload.CurrentModelMemory
		rt.MemoryUsedBytes = &v
	}
	if payload.FinalCeiling != nil && *payload.FinalCeiling > 0 {
		v := *payload.FinalCeiling
		rt.MemoryLimitBytes = &v
	}

	for _, m := range payload.Models {
		key := strings.TrimSpace(m.ModelAlias)
		if key == "" {
			key = strings.TrimSpace(m.ID)
		}
		if key == "" {
			continue
		}

		var state policy.ModelLoadState
		switch {
		case m.IsLoading:
			state = policy.ModelStateLoading
		case m.Loaded != nil && *m.Loaded:
			state = policy.ModelStateLoaded
		case m.Loaded != nil && !*m.Loaded:
			state = policy.ModelStateUnloaded
		default:
			continue
		}

		mr := policy.ModelRuntime{State: state}
		if state == policy.ModelStateLoaded && m.ActualSize != nil && *m.ActualSize > 0 {
			v := *m.ActualSize
			mr.MemoryBytes = &v
		}
		rt.Models[key] = mr
	}

	return rt, nil
}

func parseOllamaPS(body []byte) (policy.UpstreamRuntime, error) {
	var payload struct {
		Models *[]struct {
			Name     string `json:"name"`
			Model    string `json:"model"`
			SizeVRAM *int64 `json:"size_vram"`
		} `json:"models"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return policy.UpstreamRuntime{}, fmt.Errorf("decode ollama ps: %w", err)
	}
	if payload.Models == nil {
		return policy.UpstreamRuntime{}, errors.New("decode ollama ps: missing models array")
	}

	models := *payload.Models
	rt := policy.UpstreamRuntime{
		Models:          make(map[string]policy.ModelRuntime, len(models)),
		DefaultUnloaded: true,
	}

	var totalVRAM int64
	allHaveVRAM := len(models) > 0
	overflow := false
	for _, m := range models {
		key := strings.TrimSpace(m.Name)
		if key == "" {
			key = strings.TrimSpace(m.Model)
		}
		if key == "" {
			allHaveVRAM = false
			continue
		}

		mr := policy.ModelRuntime{State: policy.ModelStateLoaded}
		if m.SizeVRAM != nil && *m.SizeVRAM >= 0 {
			v := *m.SizeVRAM
			mr.MemoryBytes = &v
			if v > math.MaxInt64-totalVRAM {
				overflow = true
			} else {
				totalVRAM += v
			}
		} else {
			allHaveVRAM = false
		}
		rt.Models[key] = mr
		if short, ok := strings.CutSuffix(key, ":latest"); ok && short != "" {
			if _, exists := rt.Models[short]; !exists {
				rt.Models[short] = mr
			}
		}
	}

	if len(models) == 0 {
		zero := int64(0)
		rt.MemoryUsedBytes = &zero
	} else if allHaveVRAM && !overflow {
		rt.MemoryUsedBytes = &totalVRAM
	}

	return rt, nil
}

func parseLMStudioModels(body []byte) (policy.UpstreamRuntime, error) {
	var payload struct {
		Data []struct {
			ID    string `json:"id"`
			State string `json:"state"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return policy.UpstreamRuntime{}, fmt.Errorf("decode lmstudio models: %w", err)
	}

	rt := policy.UpstreamRuntime{
		Models: make(map[string]policy.ModelRuntime, len(payload.Data)),
	}
	for _, m := range payload.Data {
		id := strings.TrimSpace(m.ID)
		if id == "" {
			continue
		}
		switch strings.ToLower(strings.TrimSpace(m.State)) {
		case "loaded":
			rt.Models[id] = policy.ModelRuntime{State: policy.ModelStateLoaded}
		case "not-loaded":
			rt.Models[id] = policy.ModelRuntime{State: policy.ModelStateUnloaded}
		}
	}

	return rt, nil
}
