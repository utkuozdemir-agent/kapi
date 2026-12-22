package policy

import (
	"cmp"

	"github.com/utkuozdemir/kapi/internal/config"
)

// ModelLoadState reports whether a model is currently resident in upstream memory.
type ModelLoadState string

const (
	ModelStateLoaded   ModelLoadState = "loaded"
	ModelStateLoading  ModelLoadState = "loading"
	ModelStateUnloaded ModelLoadState = "unloaded"
)

// ModelRuntime holds ephemeral per-model runtime telemetry reported by an upstream adapter.
type ModelRuntime struct {
	State         ModelLoadState
	MemoryBytes   *int64
	SizeBytes     *int64 // the memory which the model needs, also when it is not loaded
	Kind          string
	ContextWindow int
	Capabilities  config.ModelCapabilities
}

// UpstreamRuntime holds ephemeral runtime telemetry for one upstream.
// Values are treated as immutable once recorded and never persisted to state.yaml.
type UpstreamRuntime struct {
	MemoryUsedBytes  *int64
	MemoryLimitBytes *int64
	Error            string
	Models           map[string]ModelRuntime
	DefaultUnloaded  bool
}

// RecordUpstreamRuntime stores the latest successful runtime telemetry snapshot for upstreamID.
func (e *Engine) RecordUpstreamRuntime(upstreamID string, rt UpstreamRuntime) {
	rt.Error = ""

	e.mu.Lock()
	defer e.mu.Unlock()

	e.upstreamRuntime[upstreamID] = rt

	// The queue keeps the last known values, because an upstream can miss a poll while it is busy.
	changed := false
	if rt.MemoryLimitBytes != nil {
		changed = e.memoryLimits[upstreamID] != *rt.MemoryLimitBytes
		e.memoryLimits[upstreamID] = *rt.MemoryLimitBytes
	}
	for id, mr := range rt.Models {
		ref := modelRef{upstream: upstreamID, model: id}
		if size := cmp.Or(positive(mr.SizeBytes), positive(mr.MemoryBytes)); size != 0 && size != e.modelSizes[ref] {
			e.modelSizes[ref] = size
			changed = true
		}
	}
	if changed {
		e.dispatchLocked(e.upstreamGroups[upstreamID], e.now())
	}
}

func positive(n *int64) int64 {
	if n == nil {
		return 0
	}

	return max(*n, 0)
}

// RecordUpstreamRuntimeError replaces upstreamID's runtime snapshot with an error marker,
// dropping stale memory and model residency values immediately.
func (e *Engine) RecordUpstreamRuntimeError(upstreamID, errMsg string) {
	e.mu.Lock()
	e.upstreamRuntime[upstreamID] = UpstreamRuntime{Error: errMsg}
	e.mu.Unlock()
}

// ClearUpstreamRuntime removes any cached runtime telemetry for upstreamID.
func (e *Engine) ClearUpstreamRuntime(upstreamID string) {
	e.mu.Lock()
	delete(e.upstreamRuntime, upstreamID)
	e.mu.Unlock()
}

// ModelRuntimeStateForUpstream returns the current best-effort residency state for
// (upstreamID, modelID) from the ephemeral in-memory telemetry map, or empty string when unknown.
func (e *Engine) ModelRuntimeStateForUpstream(upstreamID, modelID string) ModelLoadState {
	e.mu.Lock()
	defer e.mu.Unlock()

	return e.modelStateLocked(upstreamID, modelID)
}

func (e *Engine) modelStateLocked(upstreamID, modelID string) ModelLoadState {
	rt, ok := e.upstreamRuntime[upstreamID]
	if !ok || rt.Error != "" {
		return ""
	}
	norm := e.normalizeModelLocked(modelID)
	if mr, found := rt.Models[norm]; found {
		return mr.State
	}
	if rt.DefaultUnloaded {
		return ModelStateUnloaded
	}

	return ""
}

func (e *Engine) populateRuntimeLocked(snap *Snapshot) {
	if len(e.upstreamRuntime) == 0 {
		return
	}

	snap.UpstreamRuntime = make(map[string]UpstreamRuntime, len(e.upstreamRuntime))
	for uid, rt := range e.upstreamRuntime {
		// Only aggregate fields are copied; callers read per-model state via snap.ModelRuntime.
		snap.UpstreamRuntime[uid] = UpstreamRuntime{
			MemoryUsedBytes:  rt.MemoryUsedBytes,
			MemoryLimitBytes: rt.MemoryLimitBytes,
			Error:            rt.Error,
			DefaultUnloaded:  rt.DefaultUnloaded,
		}
	}

	snap.ModelRuntime = make(map[string]ModelRuntime, len(snap.DiscoveredModels))
	snap.UpstreamModelRuntime = make(map[string]map[string]ModelRuntime, len(e.upstreamRuntime))
	for _, m := range snap.DiscoveredModels {
		primaryUID := snap.ModelUpstreams[m]
		candidates := snap.ModelUpstreamLists[m]
		if len(candidates) == 0 && primaryUID != "" {
			candidates = []string{primaryUID}
		}

		for _, uid := range candidates {
			rt, ok := e.upstreamRuntime[uid]
			if !ok || rt.Error != "" {
				continue
			}
			var (
				mr    ModelRuntime
				found bool
			)
			if raw, ok := rt.Models[m]; ok {
				mr = raw
				found = true
			} else if rt.DefaultUnloaded {
				mr = ModelRuntime{State: ModelStateUnloaded}
				found = true
			}
			if !found {
				continue
			}
			if snap.UpstreamModelRuntime[uid] == nil {
				snap.UpstreamModelRuntime[uid] = make(map[string]ModelRuntime)
			}
			snap.UpstreamModelRuntime[uid][m] = mr
			if uid == primaryUID {
				snap.ModelRuntime[m] = mr
				applyRuntimeMetadata(snap, m, mr)
			}
		}
	}

	if len(snap.UpstreamModelRuntime) == 0 {
		snap.UpstreamModelRuntime = nil
	}
	if len(snap.ModelRuntime) == 0 {
		snap.ModelRuntime = nil
	}
}

func applyRuntimeMetadata(snap *Snapshot, modelID string, mr ModelRuntime) {
	if mr.Kind != "" && snap.ModelKinds[modelID] == "" {
		if snap.ModelKinds == nil {
			snap.ModelKinds = make(map[string]string)
		}
		snap.ModelKinds[modelID] = mr.Kind
	}
	if mr.ContextWindow > 0 && snap.ModelContextWindows[modelID] == 0 {
		if snap.ModelContextWindows == nil {
			snap.ModelContextWindows = make(map[string]int)
		}
		snap.ModelContextWindows[modelID] = mr.ContextWindow
	}
	if mr.Capabilities.HasAny() {
		if snap.ModelCapabilities == nil {
			snap.ModelCapabilities = make(map[string]config.ModelCapabilities)
		}
		snap.ModelCapabilities[modelID] = snap.ModelCapabilities[modelID].MergeDefaults(mr.Capabilities)
	}
}
