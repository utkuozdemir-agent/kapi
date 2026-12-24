package proxy

import "github.com/utkuozdemir/kapi/internal/config"

// resolveModelAlias maps a stable public model name to its underlying
// model, exactly once. Names that are not aliases pass through unchanged.
// An alias whose target is not currently advertised is returned unresolved
// (the caller sees the alias name), so a request is never silently sent to
// a different model.
// resolveModelAlias resolves a configured alias to its target. The
// second return value reports whether the request used a configured
// alias, so the caller can fail closed when the target is not currently
// advertised instead of forwarding the unresolved alias name.
func (s *Server) resolveModelAlias(model string) (string, bool) {
	if len(s.cfg.ModelAliases) == 0 {
		return model, false
	}
	a, ok := s.cfg.ModelAliases[model]
	if !ok {
		return model, false
	}
	// A name advertised by an upstream before alias publication keeps
	// its own route and must not be rewritten. advertisedModels holds
	// only upstream-advertised names, never alias names.
	if s.isRealAdvertised(model) {
		return model, false
	}
	if !s.aliasTargetAdvertised(a.Target) {
		return model, true
	}
	return a.Target, true
}

func (s *Server) isRealAdvertised(model string) bool {
	s.routeMu.RLock()
	defer s.routeMu.RUnlock()
	_, ok := s.advertisedModels[model]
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

// aliasForModel returns the configured alias entry for a requested
// name, or false when the name is not an alias or is also a real
// advertised model.
func (s *Server) aliasForModel(model string) (config.ModelAliasConfig, bool) {
	a, ok := s.cfg.ModelAliases[model]
	if !ok || s.isRealAdvertised(model) {
		return config.ModelAliasConfig{}, false
	}
	return a, true
}
