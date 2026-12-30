package browser

import (
	"testing"
	"time"
)

func TestHostCacheRespectsDNSTTL(t *testing.T) {
	s := &Session{
		hostCache: map[string]bool{"stale.example": true, "fresh.example": true},
		hostCacheAt: map[string]time.Time{
			"stale.example": time.Now().Add(-time.Minute),
			"fresh.example": time.Now().Add(time.Minute),
		},
	}
	if !s.hostPublic("fresh.example") {
		t.Fatal("fresh cached host should be allowed without re-resolving")
	}
	if s.hostCache["fresh.example"] != true {
		t.Fatalf("fresh cache entry mutated")
	}
	// Expired entry must not be trusted: the fake domain cannot resolve, so the
	// verdict becomes false (instead of returning the stale true).
	if s.hostPublic("stale.example") {
		t.Fatal("expired DNS cache entry was trusted")
	}
	if s.hostCache["stale.example"] != false {
		t.Fatalf("stale host cache not refreshed: %+v", s.hostCache)
	}
	if s.hostCacheAt["stale.example"].Before(time.Now()) {
		t.Fatalf("refreshed entry expiry not in future: %v", s.hostCacheAt["stale.example"])
	}
	t.Setenv("FORGE_BROWSER_DNS_TTL_SEC", "0")
	if ttl := browserDNSCacheTTL(); ttl != 0 {
		t.Fatalf("ttl with env 0 = %v, want 0", ttl)
	}
}
