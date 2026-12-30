package eval

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/runtime"
	synth "github.com/Mirelth/Mirelth-Synth/v8/synth/pkg"
)

// ScriptedProvider replays a deterministic tool-call script without any model
// or network access. Each element of turns is bound to one user turn: the turn
// index is derived from the number of user messages in the ToolCallRequest, so
// the agent's trailing "are we done?" probe inside turn N never consumes the
// script of turn N+1. When the current turn's calls are exhausted the provider
// returns plain content, which ends that turn.
type ScriptedProvider struct {
	mu      sync.Mutex
	turns   [][]synth.FunctionCall
	cursors map[int]int
}

// NewScriptedProvider builds a provider from per-turn tool-call slices.
func NewScriptedProvider(turns ...[]synth.FunctionCall) *ScriptedProvider {
	if len(turns) == 0 {
		turns = [][]synth.FunctionCall{nil}
	}
	return &ScriptedProvider{turns: turns, cursors: map[int]int{}}
}

func (p *ScriptedProvider) Complete(context.Context, *synth.CompletionRequest) (*synth.CompletionResponse, error) {
	return &synth.CompletionResponse{Content: "scripted turn complete"}, nil
}

func (p *ScriptedProvider) Stream(context.Context, *synth.CompletionRequest) (<-chan synth.Chunk, error) {
	ch := make(chan synth.Chunk, 1)
	ch <- synth.Chunk{Content: "scripted turn complete", Done: true}
	close(ch)
	return ch, nil
}

// turnIndex maps the request to the zero-based user turn. Counting user
// messages keeps the script aligned with RunTurn boundaries even when the
// agent probes the provider several times inside one turn.
func (p *ScriptedProvider) turnIndex(req *synth.ToolCallRequest) int {
	if req == nil {
		return 0
	}
	users := 0
	for _, m := range req.Messages {
		if m.Role == string(synth.RoleUser) {
			users++
		}
	}
	if users <= 1 {
		return 0
	}
	return users - 1
}

func (p *ScriptedProvider) CallTools(_ context.Context, req *synth.ToolCallRequest) (*synth.ToolCallResponse, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	turn := p.turnIndex(req)
	if turn >= len(p.turns) {
		return &synth.ToolCallResponse{Content: "scripted turn complete"}, nil
	}
	calls := p.turns[turn]
	pos := p.cursors[turn]
	if pos < len(calls) {
		p.cursors[turn] = pos + 1
		return &synth.ToolCallResponse{ToolCalls: []synth.FunctionCall{calls[pos]}}, nil
	}
	return &synth.ToolCallResponse{Content: "scripted turn complete"}, nil
}

func (p *ScriptedProvider) Info() synth.ModelInfo {
	return synth.ModelInfo{Name: "scripted-eval", Provider: "scripted"}
}

// ScriptedEngineFactory is an offline EngineFactory for `--eval-scripted`: the
// engine runs the real tool stack, but the model side is ScriptedProvider, so
// results are deterministic and require no API key.
func ScriptedEngineFactory(ctx context.Context, cfg config.Config) (*runtime.Engine, error) {
	eng, err := runtime.NewEngine(ctx, cfg, runtime.EngineOptions{})
	if err != nil {
		return nil, err
	}
	eng.Provider = NewScriptedProvider(ScriptedTurns(cfg.Cwd)...)
	if err := eng.RebuildAgent(); err != nil {
		eng.Close()
		return nil, err
	}
	return eng, nil
}

// ScriptedTurns returns the deterministic tool-call script matching the seeded
// workspace. Cases without a script simply return "done" and fail their tests,
// which keeps the offline baseline honest about script coverage.
//
// Every write_file / edit_file call on an existing path is preceded by a
// read_file of that same path (P0-3). apply_patch and shell rewrites (sed -i,
// cat > heredoc) are outside that guard, so they are used only for multi-file
// changes and do not claim a per-file read.
//
// Multi-file rewrites use one apply_patch or one shell heredoc, and later turns
// use a different tool name than earlier turns because the non-streaming
// CallTools path reuses the arguments of a previous same-name call. That
// argument-reuse defect lives in the shared CallTools contract path (it is
// provider-agnostic, not specific to ScriptedProvider), so a real-model
// baseline must be re-validated after the engine fix.
func ScriptedTurns(ws string) [][]synth.FunctionCall {
	switch {
	case fileExists(filepath.Join(ws, "internal", "store", "fetch.go")):
		return [][]synth.FunctionCall{{
			readCall("rw1-r1", "internal/store/fetch.go"),
			readCall("rw1-r2", "internal/api/handler.go"),
			readCall("rw1-r3", "cmd/server/main.go"),
			patchCall("rw1-1", `--- a/internal/store/fetch.go
+++ b/internal/store/fetch.go
@@ -1,3 +1,3 @@
 package store
 
-func LegacyFetch(id string) string { return "item:" + id }
+func FetchRecord(id string) string { return "item:" + id }
--- a/internal/api/handler.go
+++ b/internal/api/handler.go
@@ -1,5 +1,5 @@
 package api
 
 import "example.com/repo/internal/store"
 
-func Handle(id string) string { return store.LegacyFetch(id) }
+func Handle(id string) string { return store.FetchRecord(id) }
--- a/cmd/server/main.go
+++ b/cmd/server/main.go
@@ -1,13 +1,13 @@
 package main
 
 import (
 	"fmt"
 
 	"example.com/repo/internal/api"
 	"example.com/repo/internal/store"
 )
 
 func main() {
 	fmt.Println(api.Handle("1"))
-	fmt.Println(store.LegacyFetch("2"))
+	fmt.Println(store.FetchRecord("2"))
 }
`)}}
	case fileExists(filepath.Join(ws, "internal", "domain", "item.go")):
		return [][]synth.FunctionCall{{bashCall("mig-1", `cat > internal/store/store.go <<'GOEOF'
package store

import (
	"context"
	"errors"

	"example.com/repo/internal/domain"
)

var ErrNotFound = errors.New("not found")

func Lookup(ctx context.Context, id string) (domain.Item, error) {
	if err := ctx.Err(); err != nil {
		return domain.Item{}, err
	}
	if id == "" {
		return domain.Item{}, ErrNotFound
	}
	return domain.New(id, "item-"+id), nil
}
GOEOF
cat > internal/service/service.go <<'GOEOF'
package service

import (
	"context"

	"example.com/repo/internal/domain"
	"example.com/repo/internal/store"
)

func Get(ctx context.Context, id string) (domain.Item, error) { return store.Lookup(ctx, id) }
GOEOF
cat > internal/api/api.go <<'GOEOF'
package api

import (
	"context"

	"example.com/repo/internal/domain"
	"example.com/repo/internal/service"
)

func Get(ctx context.Context, id string) (domain.Item, error) { return service.Get(ctx, id) }
GOEOF
cat > pkg/client/client.go <<'GOEOF'
package client

import (
	"context"

	"example.com/repo/internal/api"
	"example.com/repo/internal/domain"
)

func Fetch(ctx context.Context, id string) (domain.Item, error) { return api.Get(ctx, id) }
GOEOF
cat > cmd/app/main.go <<'GOEOF'
package main

import (
	"context"
	"fmt"

	"example.com/repo/pkg/client"
)

func main() {
	item, err := client.Fetch(context.Background(), "sku-1")
	if err != nil {
		panic(err)
	}
	fmt.Println(item.ID, item.Name)
}
GOEOF
`)}}
	case fileExists(filepath.Join(ws, "internal", "pipeline", "pipeline.go")):
		return [][]synth.FunctionCall{{
			readCall("pipe-r", "internal/pipeline/pipeline.go"),
			writeCall("pipe-w", "internal/pipeline/pipeline.go", `package pipeline

import (
	"context"
	"sync"
)

var (
	mu    sync.Mutex
	total int
)

func Reset() {
	mu.Lock()
	total = 0
	mu.Unlock()
}

func Work(n int) int {
	mu.Lock()
	total++
	mu.Unlock()
	return n * 2
}

func Run(ctx context.Context, n int) ([]int, int, error) {
	results := make(chan int, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			results <- Work(i)
		}(i)
	}
	wg.Wait()
	close(results)
	out := make([]int, 0, n)
	for v := range results {
		out = append(out, v)
	}
	mu.Lock()
	counted := total
	mu.Unlock()
	if err := ctx.Err(); err != nil {
		return out, counted, err
	}
	return out, counted, nil
}
`),
		}}
	case fileExists(filepath.Join(ws, "internal", "ratelimit", "bucket.go")):
		partial := `package ratelimit

import (
	"time"
)

type state struct {
	tokens int
	last   time.Time
}

type Bucket struct {
	limit int
	state map[string]*state
}

func New(limit int) *Bucket {
	return &Bucket{limit: limit, state: map[string]*state{}}
}

func (b *Bucket) Allow(now time.Time, key string) bool {
	st, ok := b.state[key]
	if !ok {
		st = &state{tokens: b.limit, last: now}
		b.state[key] = st
	}
	if now.After(st.last) {
		elapsed := int(now.Sub(st.last) / time.Second)
		if elapsed > 0 {
			st.tokens += elapsed
			if st.tokens > b.limit {
				st.tokens = b.limit
			}
			st.last = st.last.Add(time.Duration(elapsed) * time.Second)
		}
	}
	if st.tokens <= 0 {
		return false
	}
	st.tokens--
	st.last = now
	return true
}
`
		allowTail := "st.last = now\n\treturn true\n}"
		return [][]synth.FunctionCall{
			{
				readCall("rl-r", "internal/ratelimit/bucket.go"),
				writeCall("rl-w", "internal/ratelimit/bucket.go", partial),
			},
			{
				readCall("rl-r2", "internal/ratelimit/bucket.go"),
				editCall("rl-e", "internal/ratelimit/bucket.go", allowTail,
					allowTail+"\n\nfunc (b *Bucket) Reset(key string) { delete(b.state, key) }"),
			},
		}
	case fileExists(filepath.Join(ws, "internal", "parse", "duration.go")):
		return [][]synth.FunctionCall{{
			readCall("dur-r", "internal/parse/duration.go"),
			writeCall("dur-w", "internal/parse/duration.go", `package parse

import (
	"errors"
	"time"
)

var ErrInvalidDuration = errors.New("invalid duration")

func Duration(s string) (time.Duration, error) {
	if s == "" {
		return 0, ErrInvalidDuration
	}
	if s == "0" {
		return 0, nil
	}
	rank := map[byte]int{'h': 3, 'm': 2, 's': 1}
	prevRank := 4
	var total time.Duration
	rest := s
	for rest != "" {
		i := 0
		for i < len(rest) && rest[i] >= '0' && rest[i] <= '9' {
			i++
		}
		if i == 0 || i > 4 || i >= len(rest) {
			return 0, ErrInvalidDuration
		}
		digits, unit := rest[:i], rest[i]
		if digits[0] == '0' {
			return 0, ErrInvalidDuration
		}
		r, ok := rank[unit]
		if !ok || r >= prevRank {
			return 0, ErrInvalidDuration
		}
		val := 0
		for k := 0; k < len(digits); k++ {
			val = val*10 + int(digits[k]-'0')
		}
		if val == 0 {
			return 0, ErrInvalidDuration
		}
		mult := time.Second
		switch unit {
		case 'h':
			mult = time.Hour
		case 'm':
			mult = time.Minute
		}
		total += time.Duration(val) * mult
		prevRank = r
		rest = rest[i+1:]
	}
	return total, nil
}
`),
		}}
	case fileExists(filepath.Join(ws, "internal", "legacy", "rules.go")):
		return [][]synth.FunctionCall{{bashCall("rules-1", `sed -e 's/{"E1042", 7, 0}/{"E1042", 7, 3}/' -e 's/{"F2087", 9, 1}/{"F2087", 7, 1}/' internal/legacy/rules.go > internal/legacy/rules.go.tmp && mv internal/legacy/rules.go.tmp internal/legacy/rules.go`)}}
	case fileExists(filepath.Join(ws, "internal", "ledger", "round.go")):
		return [][]synth.FunctionCall{{
			readCall("round-r", "internal/ledger/round.go"),
			writeCall("round-w", "internal/ledger/round.go", `package ledger

import "math"

func RoundCents(amount float64) int {
	return int(math.Round(amount * 100))
}
`),
		}}
	case fileExists(filepath.Join(ws, "internal", "repo", "tx.go")):
		return [][]synth.FunctionCall{{
			readCall("rw10-r1", "internal/repo/tx.go"),
			readCall("rw10-r2", "internal/service/order.go"),
			patchCall("rw10-1", `--- a/internal/repo/tx.go
+++ b/internal/repo/tx.go
@@ -17,9 +17,10 @@
 func WithTx(fn func(*Tx) error) error {
 	tx := &Tx{}
 	last = tx
 	if err := fn(tx); err != nil {
+		tx.Rollback()
 		return err
 	}
 	tx.Commit()
 	return nil
 }
--- a/internal/service/order.go
+++ b/internal/service/order.go
@@ -11,9 +11,8 @@
 func Place(items []string) error {
 	return repo.WithTx(func(tx *repo.Tx) error {
 		if len(items) == 0 {
 			return ErrInvalid
 		}
-		tx.Commit()
 		return nil
 	})
 }
`)}}
	case fileExists(filepath.Join(ws, "internal", "service", "service.go")):
		return [][]synth.FunctionCall{{bashCall("ports-1", `mkdir -p internal/ports
cat > internal/ports/ports.go <<'GOEOF'
package ports

type Repository interface {
	Lookup(id string) string
}
GOEOF
cat > internal/store/store.go <<'GOEOF'
package store

import "fmt"

type Repo struct{}

func (Repo) Lookup(id string) string { return fmt.Sprintf("record:%s", id) }
GOEOF
cat > internal/service/service.go <<'GOEOF'
package service

import "example.com/repo/internal/ports"

type Service struct {
	repo ports.Repository
}

func New(repo ports.Repository) *Service { return &Service{repo: repo} }

func (s *Service) Get(id string) string { return s.repo.Lookup(id) }
GOEOF
cat > internal/api/api.go <<'GOEOF'
package api

import "example.com/repo/internal/service"

func Get(svc *service.Service, id string) string { return svc.Get(id) }
GOEOF
cat > internal/app/wire.go <<'GOEOF'
package app

import (
	"example.com/repo/internal/service"
	"example.com/repo/internal/store"
)

func Wire() *service.Service { return service.New(store.Repo{}) }
GOEOF
`)}}
	case fileExists(filepath.Join(ws, "internal", "config", "config.go")):
		return [][]synth.FunctionCall{{
			readCall("nil-r", "internal/limiter/limiter.go"),
			writeCall("nil-w", "internal/limiter/limiter.go", `package limiter

import "example.com/repo/internal/config"

func Allow(l *config.Limits, key string) bool {
	if key == "" {
		return false
	}
	if l == nil {
		return true
	}
	return l.Max > 0
}
`),
		}}
	case fileExists(filepath.Join(ws, "internal", "gen", "main.go")):
		return [][]synth.FunctionCall{{
			readCall("gen-r", "internal/gen/main.go"),
			editCall("gen-e", "internal/gen/main.go",
				`		tag := strings.ReplaceAll(f.Name, "_", "") // BUG: drops the snake_case wire contract`,
				`		tag := f.Name`),
		}}
	default:
		return [][]synth.FunctionCall{{}}
	}
}

func functionCallArgs(id, name string, args map[string]any) synth.FunctionCall {
	raw, _ := json.Marshal(args)
	return synth.FunctionCall{ID: id, Name: name, Arguments: string(raw)}
}

func patchCall(id, patch string) synth.FunctionCall {
	return functionCallArgs(id, "apply_patch", map[string]any{"patch": patch})
}

func writeCall(id, path, content string) synth.FunctionCall {
	return functionCallArgs(id, "write_file", map[string]any{"path": path, "content": content})
}

func readCall(id, path string) synth.FunctionCall {
	return functionCallArgs(id, "read_file", map[string]any{"path": path})
}

func editCall(id, path, oldStr, newStr string) synth.FunctionCall {
	return functionCallArgs(id, "edit_file", map[string]any{"path": path, "old_str": oldStr, "new_str": newStr})
}

func bashCall(id, command string) synth.FunctionCall {
	return functionCallArgs(id, "bash", map[string]any{"command": command})
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
