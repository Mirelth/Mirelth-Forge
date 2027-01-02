package runtime

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

// BillingEntry is one immutable append-only billing record written to
// <dataDir>/billing.jsonl. Unknown usage or pricing is encoded as JSON null
// (nil pointers) rather than a fabricated zero; estimated usage is marked with
// estimated=true.
type BillingEntry struct {
	Timestamp           string   `json:"timestamp"`
	PriceTableVersion   string   `json:"priceTableVersion"`
	SessionID           string   `json:"sessionId,omitempty"`
	TurnID              string   `json:"turnId,omitempty"`
	Agent               string   `json:"agent"`
	Worker              string   `json:"worker,omitempty"`
	Model               string   `json:"model"`
	Provider            string   `json:"provider,omitempty"`
	Tool                string   `json:"tool,omitempty"`
	PromptTokens        *int     `json:"promptTokens"`
	CompletionTokens    *int     `json:"completionTokens"`
	TotalTokens         *int     `json:"totalTokens"`
	CacheReadTokens     *int     `json:"cacheReadTokens"`
	CacheCreationTokens *int     `json:"cacheCreationTokens"`
	CostUSD             *float64 `json:"costUsd"`
	Estimated           bool     `json:"estimated,omitempty"`
}

// BillingLedger appends immutable billing records to billing.jsonl.
type BillingLedger struct {
	mu   sync.Mutex
	path string
}

// NewBillingLedger returns a ledger rooted in dataDir, or nil when dataDir is empty.
func NewBillingLedger(dataDir string) *BillingLedger {
	if dataDir == "" {
		return nil
	}
	return &BillingLedger{path: filepath.Join(dataDir, "billing.jsonl")}
}

func (b *BillingLedger) Path() string {
	if b == nil {
		return ""
	}
	return b.path
}

// Append writes one record. The ledger is append-only (never rewrites or
// truncates prior entries), filling in the timestamp and price table version
// when absent.
func (b *BillingLedger) Append(entry BillingEntry) error {
	if b == nil || b.path == "" {
		return nil
	}
	if entry.Timestamp == "" {
		entry.Timestamp = time.Now().UTC().Format(time.RFC3339Nano)
	}
	if entry.PriceTableVersion == "" {
		entry.PriceTableVersion = config.PricingTableVersion()
	}
	line, err := json.Marshal(entry)
	if err != nil {
		return err
	}
	line = append(line, '\n')
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := os.MkdirAll(filepath.Dir(b.path), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(b.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	_, werr := f.Write(line)
	_ = f.Close()
	return werr
}

func billingIntPtr(v int) *int           { return &v }
func billingFloatPtr(v float64) *float64 { return &v }

// recordBilling books one model call's usage. A nil usage records explicit
// nulls for token counts and cost. Unknown model pricing records costUsd null
// while preserving the actual token counts.
func (e *Engine) recordBilling(ctx context.Context, agent, worker, model, tool string, usage *synth.Usage, cacheRead, cacheCreate int, estimated bool) {
	if e == nil || e.Billing == nil {
		return
	}
	entry := BillingEntry{
		Agent:     agent,
		Worker:    worker,
		Model:     model,
		Provider:  e.Cfg.Provider,
		Tool:      tool,
		Estimated: estimated,
	}
	if e.Tree != nil {
		entry.SessionID = e.Tree.ID
	}
	if e.MemorySessionID() != "" {
		entry.SessionID = e.MemorySessionID()
	}
	if h := traceSpanFromContext(ctx); h != nil {
		entry.TurnID = h.span.TraceID
	}
	if usage == nil {
		_ = e.Billing.Append(entry)
		return
	}
	prompt := usage.PromptTokens
	completion := usage.CompletionTokens
	total := usage.TotalTokens
	if total == 0 {
		total = prompt + completion
	}
	entry.PromptTokens = billingIntPtr(prompt)
	entry.CompletionTokens = billingIntPtr(completion)
	entry.TotalTokens = billingIntPtr(total)
	entry.CacheReadTokens = billingIntPtr(cacheRead)
	entry.CacheCreationTokens = billingIntPtr(cacheCreate)
	if cost, known := config.EstimateCostUSDDetailed(model, prompt, completion, cacheRead, cacheCreate); known {
		entry.CostUSD = billingFloatPtr(cost)
	}
	_ = e.Billing.Append(entry)
}
