package config

import (
	"strings"
	"sync"
)

// Runtime models are discovered from the provider's /models endpoint at
// startup (context window, pricing, modalities). They take precedence over the
// curated table and the embedded catalog so a gateway's own metadata is used.
var (
	runtimeModelsMu sync.RWMutex
	runtimeModels   = map[string]ModelSpec{}
)

// RegisterRuntimeModel records one provider-discovered model spec. An empty ID
// is ignored; re-registration replaces the previous entry.
func RegisterRuntimeModel(spec ModelSpec) {
	id := strings.ToLower(strings.TrimSpace(spec.ID))
	if id == "" {
		return
	}
	runtimeModelsMu.Lock()
	runtimeModels[id] = spec
	runtimeModelsMu.Unlock()
}

// ResetRuntimeModels clears the discovery cache (tests and provider switches).
func ResetRuntimeModels() {
	runtimeModelsMu.Lock()
	runtimeModels = map[string]ModelSpec{}
	runtimeModelsMu.Unlock()
}

func lookupRuntimeModel(model string) (ModelSpec, bool) {
	low := strings.ToLower(strings.TrimSpace(model))
	if low == "" {
		return ModelSpec{}, false
	}
	runtimeModelsMu.RLock()
	defer runtimeModelsMu.RUnlock()
	if spec, ok := runtimeModels[low]; ok {
		return spec, true
	}
	// Provider-prefixed ids: "openkodo/<model>" matches a registered tail.
	if idx := strings.LastIndexByte(low, '/'); idx >= 0 {
		if spec, ok := runtimeModels[low[idx+1:]]; ok {
			return spec, true
		}
	}
	match := ModelSpec{}
	found := false
	for id, spec := range runtimeModels {
		if strings.HasSuffix(low, "/"+id) {
			if !found || len(id) > len(match.ID) {
				match, found = spec, true
			}
		}
	}
	return match, found
}
