package runtime

import (
	"sync"
	"time"
)

// The system prompt embeds the current date. Building it from time.Now() on
// every request means a session that crosses midnight silently changes the
// prompt prefix and busts the provider's prompt cache. The date is captured
// once when an Engine (session) is initialized and reused for every rebuild.
var (
	promptDateMu sync.RWMutex
	promptDate   string
	promptClock  = time.Now
)

// freezePromptDateAt pins the system prompt date to t's calendar day.
func freezePromptDateAt(t time.Time) string {
	s := t.Format("2006-01-02")
	promptDateMu.Lock()
	promptDate = s
	promptDateMu.Unlock()
	return s
}

// freezePromptDateNow pins the prompt date at Engine/Session initialization.
func freezePromptDateNow() string {
	return freezePromptDateAt(promptClock())
}

// promptDateSnapshot returns the frozen prompt date, freezing the current day
// on first use when no Engine initialized the snapshot yet.
func promptDateSnapshot() string {
	promptDateMu.RLock()
	s := promptDate
	promptDateMu.RUnlock()
	if s != "" {
		return s
	}
	return freezePromptDateNow()
}
