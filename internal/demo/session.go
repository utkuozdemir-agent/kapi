package demo

import (
	"math"
	"math/rand/v2"
	"time"
)

type sessionKind int

const (
	codingSession sessionKind = iota
	chatSession
	voiceSession
	documentSession
	imageSession
)

const (
	cacheBlockTokens  = 256
	compactionTokens  = 170_000 // a coding agent summarizes its context when it gets this long
	smallestOutput    = 24
	largestChatOutput = 4000
)

// request represents one request of a session.
type request struct {
	client       string
	model        string
	endpoint     string
	promptTokens int64
	cachedTokens int64
	outputTokens int64
	pause        time.Duration // time until the next request of the session
}

// session represents consecutive requests of one user which belong together, e.g., one task of a coding agent.
type session struct {
	habit  habit
	rng    *rand.Rand
	left   int
	step   int
	prompt int64
	cached int64
}

func newSession(rng *rand.Rand, h habit) *session {
	s := &session{habit: h, rng: rng}
	switch h.kind {
	case codingSession:
		s.left = 12 + rng.IntN(28)
		s.prompt = between(rng, 13_000, 24_000)
		s.cached = 11_000 // system prompt and tools, cached from the last session
	case chatSession:
		s.left = 3 + rng.IntN(7)
		s.prompt = between(rng, 300, 2200)
	case voiceSession:
		s.left = 3
	case documentSession:
		s.left = 2 * (4 + rng.IntN(10))
	case imageSession:
		s.left = 1 + rng.IntN(4)
	}

	return s
}

func between(rng *rand.Rand, low, high int64) int64 {
	return low + rng.Int64N(high-low+1)
}

func secondsBetween(rng *rand.Rand, low, high float64) time.Duration {
	return seconds(low + rng.Float64()*(high-low))
}

func seconds(s float64) time.Duration {
	return time.Duration(s * float64(time.Second))
}

// outputLength returns a token count around the passed median. Most are close to it, and a few are much longer.
func outputLength(rng *rand.Rand, median float64) int64 {
	n := int64(median * math.Exp(rng.NormFloat64()*0.7))

	return min(max(n, smallestOutput), largestChatOutput)
}

// next returns the next request, or false at the end of the session.
func (s *session) next() (request, bool) {
	if s.left == 0 {
		return request{}, false
	}
	s.left--
	defer func() { s.step++ }()

	req := request{client: s.habit.client, model: s.habit.model, endpoint: s.habit.endpoint}
	switch s.habit.kind {
	case codingSession:
		s.continueConversation(&req, 750, 900, 6200)
		req.pause = secondsBetween(s.rng, 1.5, 14)
	case chatSession:
		s.continueConversation(&req, 620, 40, 420)
		req.pause = secondsBetween(s.rng, 12, 70)
	case voiceSession:
		s.nextVoiceStep(&req)
	case documentSession:
		if s.step%2 == 0 {
			req.promptTokens = between(s.rng, 1300, 3200)
			req.outputTokens = outputLength(s.rng, 900)
			req.pause = secondsBetween(s.rng, 0.2, 0.8)
		} else {
			req.model = embedding
			req.endpoint = "/v1/embeddings"
			req.promptTokens = between(s.rng, 500, 1900)
			req.pause = secondsBetween(s.rng, 1, 5)
		}
	case imageSession:
		req.pause = secondsBetween(s.rng, 25, 90)
	}

	return req, true
}

// continueConversation sends the whole conversation again plus a new message, as chat clients do.
func (s *session) continueConversation(req *request, medianOutput float64, shortestMessage, longestMessage int64) {
	req.promptTokens = s.prompt
	req.cachedTokens = min(s.cached, s.prompt) / cacheBlockTokens * cacheBlockTokens
	req.outputTokens = outputLength(s.rng, medianOutput)

	s.cached = s.prompt + req.outputTokens
	s.prompt = s.cached + between(s.rng, shortestMessage, longestMessage)
	if s.prompt > compactionTokens {
		s.prompt = between(s.rng, 18_000, 30_000)
		s.cached = 11_000
	}
}

// nextVoiceStep is speech to text, the answer of the language model, and text to speech.
func (s *session) nextVoiceStep(req *request) {
	req.pause = secondsBetween(s.rng, 0.1, 0.3)
	switch s.step {
	case 0:
		req.model = whisper
		req.endpoint = "/v1/audio/transcriptions"
	case 1:
		req.promptTokens = between(s.rng, 2900, 3400)
		req.cachedTokens = 2816
		req.outputTokens = between(s.rng, smallestOutput, 90)
	default:
		req.model = chatterbox
		req.endpoint = "/v1/audio/speech"
	}
}

// timing represents how long the simulated server takes for a request.
type timing struct {
	load   time.Duration
	prompt time.Duration
	output time.Duration
}

func (t timing) firstToken() time.Duration { return t.load + t.prompt }
func (t timing) total() time.Duration      { return t.load + t.prompt + t.output }

func requestTiming(rng *rand.Rand, m model, req request, loaded bool) timing {
	jitter := 0.93 + rng.Float64()*0.14
	t := timing{prompt: secondsBetween(rng, 0.03, 0.09)}
	if !loaded {
		t.load = seconds(0.6 + float64(m.memory)/float64(gib)*0.12)
	}
	if m.promptTPS > 0 {
		t.prompt += seconds(float64(req.promptTokens-req.cachedTokens) / (m.promptTPS * jitter))
	}
	if m.outputTPS > 0 {
		t.output = seconds(float64(req.outputTokens) / (m.outputTPS * jitter))
	}
	if m.seconds > 0 {
		t.output = seconds(m.seconds * (0.7 + rng.Float64()*0.6))
	}

	return t
}

func pickHabit(rng *rand.Rand, habits []habit) habit {
	r := rng.Float64()
	for _, h := range habits {
		if r -= h.weight; r <= 0 {
			return h
		}
	}

	return habits[0]
}
