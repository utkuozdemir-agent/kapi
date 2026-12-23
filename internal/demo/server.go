package demo

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/utkuozdemir/kapi/internal/activity"
	"github.com/utkuozdemir/kapi/internal/fakebackend"
)

const (
	chunkInterval = 200 * time.Millisecond

	// answer is what the simulated models reply.
	answer = "This is the demo of kapi. No model runs here, the answer is always the same. "
)

// Servers contains the simulated AI servers of the demo.
type Servers struct {
	Chat   *fakebackend.Server
	Images *fakebackend.Server

	mu      sync.Mutex
	loaded  map[string]int // running requests of each model in memory
	loading map[string]bool
}

// Close stops the servers.
func (s *Servers) Close() {
	s.Chat.Close()
	s.Images.Close()
}

// StartServers starts the simulated AI servers.
func StartServers() *Servers {
	s := &Servers{loaded: map[string]int{}, loading: map[string]bool{}}

	var chat, images []fakebackend.Model
	for _, m := range models {
		entry := fakebackend.Model{
			ID: m.id, ModelType: m.apiType, MaxModelLen: m.contextWindow, LoadState: "unloaded", MemoryBytes: m.memory,
		}
		if m.kind == activity.KindImage {
			images = append(images, entry)
			continue
		}
		if m.loadedAtStart {
			entry.LoadState = "loaded"
			s.loaded[m.id] = 0
		}
		chat = append(chat, entry)
	}
	inference := http.HandlerFunc(s.serveInference)
	s.Chat = fakebackend.New(fakebackend.Config{Type: "omlx", Models: chat, Inference: inference})
	s.Images = fakebackend.New(fakebackend.Config{Type: "generic", Models: images, Inference: inference})
	s.reportMemory()

	return s
}

// simulation is an extra field in the requests of the demo users, which says what the server has to simulate.
type simulation struct {
	PromptTokens int64 `json:"prompt_tokens"`
	CachedTokens int64 `json:"cached_tokens"`
	OutputTokens int64 `json:"output_tokens"`
}

func (s *Servers) serveInference(w http.ResponseWriter, r *http.Request) {
	body := struct {
		Model      string      `json:"model"`
		Stream     bool        `json:"stream"`
		Simulation *simulation `json:"simulation"`
	}{}
	if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/") {
		body.Model = r.FormValue("model")
	} else if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, `{"error":{"message":"invalid JSON"}}`, http.StatusBadRequest)

		return
	}
	if body.Simulation == nil {
		body.Simulation = &simulation{PromptTokens: 24, OutputTokens: 60}
	}

	m := modelByID(body.Model)
	wasLoaded := true
	if m.kind != activity.KindImage {
		var ok bool
		if wasLoaded, ok = s.use(m); !ok {
			http.Error(w, `{"error":{"message":"not enough memory"}}`, http.StatusInsufficientStorage)

			return
		}
		defer s.release(m)
	}

	t := requestTiming(rand.New(rand.NewPCG(rand.Uint64(), 0)), m, request{ //nolint:gosec // simulated timing
		promptTokens: body.Simulation.PromptTokens,
		cachedTokens: body.Simulation.CachedTokens,
		outputTokens: body.Simulation.OutputTokens,
	}, wasLoaded)
	connected := sleep(r, t.load)
	if !wasLoaded { // also when the client is gone, as the server does not stop loading
		s.finishLoading(m)
	}
	if !connected || !sleep(r, t.prompt) {
		return
	}

	if body.Stream {
		streamAnswer(w, r, *body.Simulation, t.output)

		return
	}
	if !sleep(r, t.output) {
		return
	}
	writeAnswer(w, m, *body.Simulation)
}

func sleep(r *http.Request, d time.Duration) bool {
	select {
	case <-r.Context().Done():
		return false
	case <-time.After(d):
		return true
	}
}

func usageJSON(sim simulation) string {
	return fmt.Sprintf(
		`{"prompt_tokens":%d,"completion_tokens":%d,"total_tokens":%d,"prompt_tokens_details":{"cached_tokens":%d}}`,
		sim.PromptTokens, sim.OutputTokens, sim.PromptTokens+sim.OutputTokens, sim.CachedTokens,
	)
}

func writeAnswer(w http.ResponseWriter, m model, sim simulation) {
	w.Header().Set("Content-Type", "application/json")
	switch m.kind {
	case activity.KindEmbedding:
		_, _ = fmt.Fprintf(
			w,
			`{"object":"list","data":[{"object":"embedding","index":0,"embedding":[0.1,0.2,0.3]}],"usage":%s}`,
			usageJSON(sim),
		)
	case activity.KindImage:
		_, _ = fmt.Fprint(w, `{"created":1,"data":[{"revised_prompt":"demo image"}]}`)
	case activity.KindAudio, activity.KindRerank, activity.KindDecision:
		_, _ = fmt.Fprint(w, `{"text":"This is the demo of kapi."}`)
	case activity.KindChat:
		_, _ = fmt.Fprintf(w,
			`{"id":"chatcmpl-demo","object":"chat.completion","model":%q,"choices":[{"index":0,"finish_reason":"stop",`+
				`"message":{"role":"assistant","content":%q}}],"usage":%s}`,
			m.id, strings.TrimSpace(answer), usageJSON(sim))
	}
}

func streamAnswer(w http.ResponseWriter, r *http.Request, sim simulation, duration time.Duration) {
	w.Header().Set("Content-Type", "text/event-stream")
	rc := http.NewResponseController(w)
	words := strings.SplitAfter(answer, " ")
	chunks := max(int(duration/chunkInterval), len(words))
	for i := range chunks {
		_, err := fmt.Fprintf(
			w,
			"data: {\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"content\":%q}}]}\n\n",
			words[i%len(words)],
		)
		if err != nil || rc.Flush() != nil || !sleep(r, duration/time.Duration(chunks)) {
			return
		}
	}
	_, _ = fmt.Fprintf(
		w,
		"data: {\"object\":\"chat.completion.chunk\",\"choices\":[],\"usage\":%s}\n\ndata: [DONE]\n\n",
		usageJSON(sim),
	)
}

// use loads the model when needed, and unloads the largest idle ones to make room.
func (s *Servers) use(m model) (wasLoaded, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, loaded := s.loaded[m.id]; loaded {
		s.loaded[m.id]++

		return true, true
	}

	for s.loadedBytes()+m.memory > memoryLimit-8*gib { // the rest is for the prompt cache
		largest := model{}
		for id, active := range s.loaded {
			if idle := modelByID(id); active == 0 && idle.memory > largest.memory {
				largest = idle
			}
		}
		if largest.id == "" {
			return false, false
		}
		delete(s.loaded, largest.id)
		s.Chat.SetModelState(largest.id, "unloaded", 0)
	}
	s.reportMemory()
	s.loaded[m.id] = 1
	s.loading[m.id] = true
	s.Chat.SetModelState(m.id, "loading", m.memory)

	return false, true
}

func (s *Servers) finishLoading(m model) {
	s.mu.Lock()
	defer s.mu.Unlock()

	delete(s.loading, m.id)
	s.Chat.SetModelState(m.id, "loaded", m.memory)
	s.reportMemory()
}

func (s *Servers) release(m model) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.loaded[m.id]--
}

func (s *Servers) loadedBytes() int64 {
	var sum int64
	for id := range s.loaded {
		sum += modelByID(id).memory
	}

	return sum
}

func (s *Servers) reportMemory() {
	sum := s.loadedBytes()
	for id := range s.loading {
		sum -= modelByID(id).memory // a model counts when it is completely loaded
	}
	promptCache := min(9*gib+sum%(4*gib), memoryLimit-sum-gib)
	s.Chat.SetMemory(sum+promptCache, memoryLimit)
}
