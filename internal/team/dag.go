package team

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/session"
	"github.com/Mirelth/Mirelth-Forge/internal/textutil"
)

// DAGOptions configures lightweight in-process DAG execution for subagent teams.
type DAGOptions struct {
	MaxConcurrency int  // bounded parallel workers (default 4)
	MaxTotalTokens int  // optional global token budget across all DAG nodes (0 = unlimited)
	ReuseBoard     bool // reuse an already started TeamBoard run
}

// ValidateDAG verifies that task names are unique, every depends_on references
// an existing task, and the dependency graph is acyclic (Kahn's algorithm).
func ValidateDAG(tasks []SubagentTask) error {
	if len(tasks) == 0 {
		return nil
	}
	names := make(map[string]int, len(tasks))
	for i, t := range tasks {
		name := strings.TrimSpace(t.Name)
		if name == "" {
			name = fmt.Sprintf("node-%d", i+1)
		}
		if _, dup := names[name]; dup {
			return fmt.Errorf("DAG 节点名称重复：%s", name)
		}
		names[name] = i
	}
	inDeg := make([]int, len(tasks))
	adj := make([][]int, len(tasks))
	for i, t := range tasks {
		for _, dep := range t.DependsOn {
			dep = strings.TrimSpace(dep)
			if dep == "" {
				continue
			}
			j, ok := names[dep]
			if !ok {
				return fmt.Errorf("DAG 节点 %s 依赖了不存在的上游节点：%s", t.Name, dep)
			}
			if j == i {
				return fmt.Errorf("DAG 节点 %s 不能依赖自身", dep)
			}
			adj[j] = append(adj[j], i)
			inDeg[i]++
		}
	}
	var queue []int
	for i, d := range inDeg {
		if d == 0 {
			queue = append(queue, i)
		}
	}
	visited := 0
	for len(queue) > 0 {
		u := queue[0]
		queue = queue[1:]
		visited++
		for _, v := range adj[u] {
			inDeg[v]--
			if inDeg[v] == 0 {
				queue = append(queue, v)
			}
		}
	}
	if visited != len(tasks) {
		return fmt.Errorf("DAG 存在循环依赖，无法调度")
	}
	return nil
}

// RunDAG executes subagent tasks according to their `depends_on` edges with
// bounded concurrency, upstream context injection, bounded retry, shared
// read-only result caching, and optional global token budget enforcement.
func (c *Coordinator) RunDAG(ctx context.Context, goal string, tasks []SubagentTask, opts DAGOptions) ([]SubagentResult, error) {
	if len(tasks) == 0 {
		return nil, nil
	}
	normalized := make([]SubagentTask, len(tasks))
	for i, t := range tasks {
		if strings.TrimSpace(t.Name) == "" {
			role := strings.TrimSpace(t.Role)
			if role == "" {
				role = "explorer"
			}
			t.Name = fmt.Sprintf("%s-%d", role, i+1)
		}
		if t.MaxRetries > 2 {
			t.MaxRetries = 2
		}
		normalized[i] = t
	}
	if err := ValidateDAG(normalized); err != nil {
		return nil, err
	}

	maxConc := opts.MaxConcurrency
	if maxConc <= 0 {
		maxConc = 4
	}
	if !opts.ReuseBoard && c.Board != nil {
		title := strings.TrimSpace(goal)
		if title == "" {
			title = fmt.Sprintf("DAG 编排（%d 个节点）", len(normalized))
		}
		c.Board.StartRun(fmt.Sprintf("dag-%d", time.Now().UnixMilli()%1000000), "dag", title)
	}

	n := len(normalized)
	nameToIdx := make(map[string]int, n)
	for i, t := range normalized {
		nameToIdx[t.Name] = i
	}

	doneCh := make([]chan struct{}, n)
	for i := range doneCh {
		doneCh[i] = make(chan struct{})
	}
	results := make([]SubagentResult, n)

	var (
		mu          sync.Mutex
		usedTokens  int
		sharedCache = map[string]string{} // read-only cache key -> output
		sem         = make(chan struct{}, maxConc)
		wg          sync.WaitGroup
	)

	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			defer close(doneCh[idx])

			task := normalized[idx]
			// 1. Wait for all upstream dependencies to complete.
			var upstreamBuf strings.Builder
			for _, depName := range task.DependsOn {
				depName = strings.TrimSpace(depName)
				if depName == "" {
					continue
				}
				depIdx := nameToIdx[depName]
				select {
				case <-doneCh[depIdx]:
				case <-ctx.Done():
					results[idx] = SubagentResult{Name: task.Name, Role: task.Role, Err: ctx.Err()}
					return
				}
				depRes := results[depIdx]
				if depRes.Err != nil {
					results[idx] = SubagentResult{
						Name: task.Name,
						Role: task.Role,
						Err:  fmt.Errorf("上游依赖 %s 执行失败，已跳过：%w", depName, depRes.Err),
					}
					if c.Board != nil {
						c.Board.Post("coordinator", task.Name, "system", results[idx].Err.Error())
					}
					return
				}
				snippet := depRes.Output
				if trunc, ok := textutil.TruncateRunes(snippet, 1600); ok {
					snippet = trunc + "…"
				}
				fmt.Fprintf(&upstreamBuf, "<upstream-result from=%q role=%q>\n%s", depRes.Name, depRes.Role, snippet)
				if len(depRes.ChangedFiles) > 0 {
					fmt.Fprintf(&upstreamBuf, "\n[changed_files: %s]", strings.Join(depRes.ChangedFiles, ", "))
				}
				upstreamBuf.WriteString("\n</upstream-result>\n\n")
			}

			// 2. Check global token budget before acquiring worker slot.
			if opts.MaxTotalTokens > 0 {
				mu.Lock()
				over := usedTokens >= opts.MaxTotalTokens
				cur := usedTokens
				mu.Unlock()
				if over {
					results[idx] = SubagentResult{
						Name: task.Name,
						Role: task.Role,
						Err:  fmt.Errorf("已超出 DAG 全局 Token 预算（%d/%d），已熔断取消", cur, opts.MaxTotalTokens),
					}
					return
				}
			}

			if upstreamBuf.Len() > 0 {
				task.Task = upstreamBuf.String() + "Current task:\n" + task.Task
			}

			// 3. Shared cache hit for identical read-only explorer/architect/reviewer queries.
			cacheKey := strings.ToLower(strings.TrimSpace(task.Role)) + "::" + strings.Join(strings.Fields(task.Task), " ")
			isCacheable := task.Role == "" || task.Role == "explorer" || task.Role == "architect" || task.Role == "reviewer"
			if isCacheable {
				mu.Lock()
				cached, hit := sharedCache[cacheKey]
				mu.Unlock()
				if hit {
					results[idx] = SubagentResult{
						ID:     fmt.Sprintf("dag-%d-%s", idx+1, task.Name),
						Name:   task.Name,
						Role:   task.Role,
						Model:  c.Cfg.Model,
						Output: cached,
					}
					return
				}
			}

			// 4. Execute with bounded concurrency & optional retry.
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				results[idx] = SubagentResult{Name: task.Name, Role: task.Role, Err: ctx.Err()}
				return
			}

			attempts := 1 + task.MaxRetries
			var lastRes SubagentResult
			for a := 0; a < attempts; a++ {
				if ctx.Err() != nil {
					lastRes = SubagentResult{Name: task.Name, Role: task.Role, Err: ctx.Err()}
					break
				}
				subRes, derr := c.DispatchSubagents(ctx, goal, []SubagentTask{task}, true)
				if derr != nil {
					lastRes = SubagentResult{Name: task.Name, Role: task.Role, Err: derr}
					continue
				}
				if len(subRes) > 0 {
					lastRes = subRes[0]
					if lastRes.Err == nil {
						break
					}
				}
			}

			results[idx] = lastRes
			mu.Lock()
			usedTokens += session.EstimateTokens(task.Task) + session.EstimateTokens(lastRes.Output)
			if lastRes.Err == nil && isCacheable && strings.TrimSpace(lastRes.Output) != "" {
				sharedCache[cacheKey] = lastRes.Output
			}
			mu.Unlock()
		}(i)
	}

	wg.Wait()

	if !opts.ReuseBoard && c.Board != nil {
		finalStatus := StatusCompleted
		for _, r := range results {
			if r.Err != nil {
				finalStatus = StatusFailed
				break
			}
		}
		c.Board.FinishRun(finalStatus)
	}
	return results, nil
}
