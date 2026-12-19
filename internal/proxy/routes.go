package proxy

import (
	"net/http"

	"github.com/utkuozdemir/kapi/internal/activity"
	"github.com/utkuozdemir/kapi/internal/usage"
)

type bodyFormat int

const (
	bodyFormatJSON bodyFormat = iota
	bodyFormatMultipart
)

type routeSpec struct {
	Endpoint          usage.Endpoint
	Kind              activity.Kind
	BodyFormat        bodyFormat
	ExemptConcurrency bool
	ExpectsTokenUsage bool
	AllowStreamSplice bool
}

var inferenceRoutes = map[usage.Endpoint]routeSpec{
	usage.EndpointChatCompletions: {
		Endpoint:          usage.EndpointChatCompletions,
		Kind:              activity.KindChat,
		BodyFormat:        bodyFormatJSON,
		ExpectsTokenUsage: true,
		AllowStreamSplice: true,
	},
	usage.EndpointResponses: {
		Endpoint:          usage.EndpointResponses,
		Kind:              activity.KindChat,
		BodyFormat:        bodyFormatJSON,
		ExpectsTokenUsage: true,
	},
	usage.EndpointCompletions: {
		Endpoint:          usage.EndpointCompletions,
		Kind:              activity.KindChat,
		BodyFormat:        bodyFormatJSON,
		ExpectsTokenUsage: true,
		AllowStreamSplice: true,
	},
	usage.EndpointEmbeddings: {
		Endpoint:          usage.EndpointEmbeddings,
		Kind:              activity.KindEmbedding,
		BodyFormat:        bodyFormatJSON,
		ExemptConcurrency: true,
		ExpectsTokenUsage: true,
	},
	usage.EndpointMessages: {
		Endpoint:          usage.EndpointMessages,
		Kind:              activity.KindChat,
		BodyFormat:        bodyFormatJSON,
		ExpectsTokenUsage: true,
	},
	usage.EndpointAudioTranscriptions: {
		Endpoint:   usage.EndpointAudioTranscriptions,
		Kind:       activity.KindAudio,
		BodyFormat: bodyFormatMultipart,
	},
	usage.EndpointAudioSpeech: {
		Endpoint:   usage.EndpointAudioSpeech,
		Kind:       activity.KindAudio,
		BodyFormat: bodyFormatJSON,
	},
	usage.EndpointRerank: {
		Endpoint:   usage.EndpointRerank,
		Kind:       activity.KindRerank,
		BodyFormat: bodyFormatJSON,
	},
	usage.EndpointSystemOne: {
		Endpoint:          usage.EndpointSystemOne,
		Kind:              activity.KindDecision,
		BodyFormat:        bodyFormatJSON,
		ExpectsTokenUsage: true,
	},
	usage.EndpointImagesGenerations: {
		Endpoint:   usage.EndpointImagesGenerations,
		Kind:       activity.KindImage,
		BodyFormat: bodyFormatJSON,
	},
	usage.EndpointImagesEdits: {
		Endpoint:   usage.EndpointImagesEdits,
		Kind:       activity.KindImage,
		BodyFormat: bodyFormatMultipart,
	},
}

func lookupInferenceRoute(method, path string) (routeSpec, bool) {
	if method != http.MethodPost {
		return routeSpec{}, false
	}

	spec, ok := inferenceRoutes[usage.Endpoint(path)]

	return spec, ok
}

func isAllowedRoute(method, path string) bool {
	if method == http.MethodGet && (path == "/v1/models" || path == "/v1/kapi/status") {
		return true
	}

	_, ok := lookupInferenceRoute(method, path)

	return ok
}
