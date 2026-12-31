package browser

import (
	"testing"
	"time"
)

func TestAuditBrowserDNSTTLZeroBypassesCache(t *testing.T) {
	t.Setenv("FORGE_BROWSER_DNS_TTL_SEC", "0")
	s := &Session{
		hostCache:   map[string]bool{"127.0.0.1.invalid": true},
		hostCacheAt: map[string]time.Time{"127.0.0.1.invalid": time.Now().Add(time.Hour)},
	}
	// With TTL=0 the stale cached true verdict must be bypassed and re-resolved (false for .invalid).
	if s.hostPublic("127.0.0.1.invalid") {
		t.Fatal("TTL=0 must bypass cached verdict instead of returning it forever")
	}
	if _, exists := s.hostCache["example.invalid"]; exists {
		t.Fatal("TTL=0 must not insert new cache entries")
	}
}
