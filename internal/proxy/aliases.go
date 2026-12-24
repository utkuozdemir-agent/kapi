package proxy

import "github.com/utkuozdemir/kapi/internal/config"

// resolveModelAlias maps a stable public model name to its underlying
// model, exactly once. Names that are not aliases pass through unchanged.
// An alias whose target is not currently advertised is returned unresolved
// (the caller sees the alias name), so a request is never silently sent to
// a different model.
func (s *Server) resolveModelAlias(model string) string {
	if len(s.cfg.ModelAliases) == 0 {
		return model
	}
	a, ok := s.cfg.ModelAliases[model]
	if !ok {
		return model
	}
	// A real advertised model of the same name wins over an alias, so an
	// alias can never hijack a model that actually exists. This check must
	// come first: a target that is itself advertised does not make the
	// alias name real.
	if s.aliasTargetAdvertised(model) {
		return model
	}
	if !s.aliasTargetAdvertised(a.Target) {
		return model
	}
	return a.Target
}

func (s *Server) isModelAlias(model string) bool {
	_, ok := s.cfg.ModelAliases[model]
	return ok
}

// aliasTargetAdvertised reports whether an alias target is in the current
// model routes. It guards discovery and inference against pointing an alias
// at a model the upstream does not currently serve.
func (s *Server) aliasTargetAdvertised(model string) bool {
	s.routeMu.RLock()
	defer s.routeMu.RUnlock()
	return len(s.modelRoutes[model]) > 0
}

var _ = config.Config{}
