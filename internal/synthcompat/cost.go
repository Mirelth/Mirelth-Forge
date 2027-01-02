package synthcompat

import (
	"math"
	"sync"
	"sync/atomic"
	"time"
)

const pricePerMillion = 1_000_000.0

// ModelPricing describes per-1M-token input and output pricing for a model.
type ModelPricing struct {
	Model                string  `json:"model"`
	Provider             string  `json:"provider"`
	PromptPricePer1M     float64 `json:"prompt_price_per_1m"`
	CompletionPricePer1M float64 `json:"completion_price_per_1m"`
}

// EstimateCost computes USD cost for usage using table.
func EstimateCost(model string, usage Usage, table map[string]ModelPricing) float64 {
	if table == nil {
		return 0
	}
	p, ok := table[model]
	if !ok {
		return 0
	}
	promptCost := p.PromptPricePer1M * float64(usage.PromptTokens) / pricePerMillion
	completionCost := p.CompletionPricePer1M * float64(usage.CompletionTokens) / pricePerMillion
	return promptCost + completionCost
}

// CostRecord captures one recorded LLM invocation.
type CostRecord struct {
	Model            string    `json:"model"`
	PromptTokens     int       `json:"prompt_tokens"`
	CompletionTokens int       `json:"completion_tokens"`
	TotalTokens      int       `json:"total_tokens"`
	CostUSD          float64   `json:"cost_usd"`
	Timestamp        time.Time `json:"timestamp"`
	SessionID        string    `json:"session_id"`
	AgentName        string    `json:"agent_name"`
}

// BudgetConfig defines optional cost/token budget thresholds.
type BudgetConfig struct {
	MaxTotalCostUSD     float64
	MaxTokensPerCall    int
	MaxTokensPerSession int
	OnBudgetExceed      func(summary *CostSummary)
}

// CostSummary aggregates recorded usage across all calls and per model.
type CostSummary struct {
	TotalCostUSD      float64               `json:"total_cost_usd"`
	TotalPromptTokens int64                 `json:"total_prompt_tokens"`
	TotalCompTokens   int64                 `json:"total_completion_tokens"`
	TotalTokens       int64                 `json:"total_tokens"`
	CallCount         int                   `json:"call_count"`
	ByModel           map[string]*ModelCost `json:"by_model"`
}

// ModelCost aggregates usage for a single model ID.
type ModelCost struct {
	CostUSD float64 `json:"cost_usd"`
	Calls   int     `json:"calls"`
	Tokens  int64   `json:"tokens"`
}

// CostTracker records LLM usage and provides O(1) atomic budget checks.
type CostTracker struct {
	pricing map[string]ModelPricing
	budget  *BudgetConfig
	records []CostRecord
	mu      sync.RWMutex

	totalCostBits     atomic.Uint64
	totalPromptTokens atomic.Int64
	totalCompTokens   atomic.Int64
	totalTokens       atomic.Int64
	callCount         atomic.Int64
	lastTokens        atomic.Int64
}

// NewCostTracker creates a CostTracker using pricing and optional budget rules.
func NewCostTracker(pricing map[string]ModelPricing, budget *BudgetConfig) *CostTracker {
	return &CostTracker{
		pricing: pricing,
		budget:  budget,
		records: make([]CostRecord, 0),
	}
}

// Record appends a usage record and fires OnBudgetExceed if a threshold is crossed.
func (t *CostTracker) Record(model, sessionID, agentName string, usage Usage) error {
	cost := EstimateCost(model, usage, t.pricing)
	record := CostRecord{
		Model:            model,
		PromptTokens:     usage.PromptTokens,
		CompletionTokens: usage.CompletionTokens,
		TotalTokens:      usage.TotalTokens,
		CostUSD:          cost,
		Timestamp:        time.Now(),
		SessionID:        sessionID,
		AgentName:        agentName,
	}

	t.mu.Lock()
	t.records = append(t.records, record)
	for {
		oldBits := t.totalCostBits.Load()
		oldCost := math.Float64frombits(oldBits)
		newBits := math.Float64bits(oldCost + cost)
		if t.totalCostBits.CompareAndSwap(oldBits, newBits) {
			break
		}
	}
	t.totalPromptTokens.Add(int64(usage.PromptTokens))
	t.totalCompTokens.Add(int64(usage.CompletionTokens))
	t.totalTokens.Add(int64(usage.TotalTokens))
	t.callCount.Add(1)
	t.lastTokens.Store(int64(usage.TotalTokens))
	t.mu.Unlock()

	if t.CheckBudget() && t.budget != nil && t.budget.OnBudgetExceed != nil {
		t.budget.OnBudgetExceed(t.Summary())
	}
	return nil
}

// Records returns a concurrency-safe shallow copy of all recorded entries.
func (t *CostTracker) Records() []CostRecord {
	t.mu.RLock()
	defer t.mu.RUnlock()
	out := make([]CostRecord, len(t.records))
	copy(out, t.records)
	return out
}

// LastRecord returns a copy of the most recent record, or nil if empty.
func (t *CostTracker) LastRecord() *CostRecord {
	t.mu.RLock()
	defer t.mu.RUnlock()
	if len(t.records) == 0 {
		return nil
	}
	last := t.records[len(t.records)-1]
	return &last
}

// Summary aggregates all recorded entries.
func (t *CostTracker) Summary() *CostSummary {
	t.mu.RLock()
	defer t.mu.RUnlock()
	summary := &CostSummary{
		ByModel: make(map[string]*ModelCost),
	}
	for _, r := range t.records {
		summary.CallCount++
		summary.TotalCostUSD += r.CostUSD
		summary.TotalPromptTokens += int64(r.PromptTokens)
		summary.TotalCompTokens += int64(r.CompletionTokens)
		summary.TotalTokens += int64(r.TotalTokens)
		mc, ok := summary.ByModel[r.Model]
		if !ok {
			mc = &ModelCost{}
			summary.ByModel[r.Model] = mc
		}
		mc.CostUSD += r.CostUSD
		mc.Calls++
		mc.Tokens += int64(r.TotalTokens)
	}
	return summary
}

// CheckBudget reports whether any configured budget limit has been exceeded.
func (t *CostTracker) CheckBudget() bool {
	if t.budget == nil {
		return false
	}
	if t.budget.MaxTotalCostUSD > 0 && math.Float64frombits(t.totalCostBits.Load()) > t.budget.MaxTotalCostUSD {
		return true
	}
	if t.budget.MaxTokensPerSession > 0 && t.totalTokens.Load() > int64(t.budget.MaxTokensPerSession) {
		return true
	}
	if t.budget.MaxTokensPerCall > 0 && t.lastTokens.Load() > int64(t.budget.MaxTokensPerCall) {
		return true
	}
	return false
}

// Reset clears all records and atomic counters.
func (t *CostTracker) Reset() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.records = make([]CostRecord, 0)
	t.totalCostBits.Store(0)
	t.totalPromptTokens.Store(0)
	t.totalCompTokens.Store(0)
	t.totalTokens.Store(0)
	t.callCount.Store(0)
	t.lastTokens.Store(0)
}
