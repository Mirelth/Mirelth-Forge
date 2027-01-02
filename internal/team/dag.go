package team

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/session"
	"github.com/Mirelth/Mirelth-Forge/internal/textutil"
)

// DAGOptions configures lightweight in-process DAG execution for subagent teams.
type DAGOptions struct {
	MaxConcurrency int    // bounded parallel workers (default 4)
	MaxTotalTokens int    // optional global token budget across all DAG nodes (0 = unlimited)
	ReuseBoard     bool   // reuse an already started TeamBoard run
	DAGID          string // persistent DAG id; passing the same id resumes from disk
	MissionID      string // owning mission id persisted with the DAG state
	DataDir        string // overrides Cfg.DataDir for persistence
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
	stopInbox := c.beginInboxTracking(ctx)
	defer stopInbox()

	n := len(normalized)
	nameToIdx := make(map[string]int, n)
	for i, t := range normalized {
		nameToIdx[t.Name] = i
	}

	// Durable DAG state: load a previous run with the same DAGID and resume
	// completed nodes; persist node status/edges/MissionID on every transition.
	dataDir := strings.TrimSpace(opts.DataDir)
	if dataDir == "" {
		dataDir = strings.TrimSpace(c.Cfg.DataDir)
	}
	dagID := strings.TrimSpace(opts.DAGID)
	if dagID == "" {
		dagID = strings.TrimSpace(os.Getenv("FORGE_RESUME_DAG_ID"))
	}
	if dagID == "" {
		dagID = strings.TrimSpace(opts.MissionID)
	}
	if dagID == "" {
		dagID = fmt.Sprintf("dag-%d", time.Now().UnixNano())
	}
	state := &DAGState{ID: dagID, MissionID: opts.MissionID, Goal: goal}
	for _, t := range normalized {
		state.Nodes = append(state.Nodes, DAGNodeState{
			Name: t.Name, Role: t.Role, Task: t.Task,
			DependsOn: append([]string(nil), t.DependsOn...),
			Status:    DAGNodePending,
		})
	}
	for _, t := range normalized {
		for _, dep := range t.DependsOn {
			dep = strings.TrimSpace(dep)
			if dep != "" {
				state.Edges = append(state.Edges, DAGEdge{From: dep, To: t.Name})
			}
		}
	}
	var store *DAGStore
	preDone := make([]bool, n)
	results := make([]SubagentResult, n)
	if dataDir != "" {
		store = NewDAGStore(dataDir)
		if prev, lerr := store.Load(dagID); lerr == nil && prev != nil {
			prevByName := map[string]DAGNodeState{}
			for _, pn := range prev.Nodes {
				prevByName[pn.Name] = pn
			}
			state.CreatedAt = prev.CreatedAt
			for i := range state.Nodes {
				pn, ok := prevByName[state.Nodes[i].Name]
				if !ok || pn.Status != DAGNodeDone || pn.ErrMsg != "" {
					continue
				}
				state.Nodes[i].Status = DAGNodeDone
				state.Nodes[i].Output = pn.Output
				state.Nodes[i].ChangedFiles = append([]string(nil), pn.ChangedFiles...)
				state.Nodes[i].Branch = pn.Branch
				state.Nodes[i].WorktreePath = pn.WorktreePath
				state.Nodes[i].MissionID = pn.MissionID
				state.Nodes[i].Attempts = pn.Attempts
				state.Nodes[i].Tokens = pn.Tokens
				state.Nodes[i].PromptTokens = pn.PromptTokens
				state.Nodes[i].CompletionTokens = pn.CompletionTokens
				state.Nodes[i].CostUSD = pn.CostUSD
				state.Nodes[i].Turns = pn.Turns
				var wtHandle *WorktreeHandle
				var patchText string
				if pn.WorktreePath != "" {
					if info, serr := os.Stat(pn.WorktreePath); serr == nil && info.IsDir() {
						repoRoot, _ := RepoRoot(c.Cfg.Cwd)
						if repoRoot == "" {
							repoRoot, _ = RepoRoot(pn.WorktreePath)
						}
						wtHandle = &WorktreeHandle{
							RepoRoot: repoRoot,
							Path:     pn.WorktreePath,
							Branch:   pn.Branch,
							ID:       sanitizeWorktreeID(state.Nodes[i].Name),
						}
						_, patchText = wtHandle.CaptureChanges()
					}
				}
				results[i] = SubagentResult{
					ID: fmt.Sprintf("dag-%d-%s", i+1, state.Nodes[i].Name), Name: state.Nodes[i].Name,
					Role: state.Nodes[i].Role, Model: c.Cfg.Model,
					Output: pn.Output, ChangedFiles: append([]string(nil), pn.ChangedFiles...),
					Branch: pn.Branch, WorktreePath: pn.WorktreePath, MissionID: pn.MissionID,
					PatchText: patchText, worktree: wtHandle,
					PromptTokens: pn.PromptTokens, CompletionTokens: pn.CompletionTokens,
					TotalTokens: pn.Tokens, CostUSD: pn.CostUSD, Turns: pn.Turns,
				}
				preDone[i] = true
			}
		}
		_ = store.Save(state)
	}
	tracker := newDAGTracker(store, state)

	doneCh := make([]chan struct{}, n)
	for i := range doneCh {
		doneCh[i] = make(chan struct{})
	}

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
			if preDone[idx] {
				return
			}
			defer func() {
				res := results[idx]
				tracker.update(normalized[idx].Name, func(node *DAGNodeState) {
					if res.Err != nil {
						node.ErrMsg = res.Err.Error()
						if strings.Contains(res.Err.Error(), "跳过") {
							node.Status = DAGNodeSkipped
						} else {
							node.Status = DAGNodeFailed
						}
					} else {
						node.Status = DAGNodeDone
						node.ErrMsg = ""
					}
					node.Output = res.Output
					node.ChangedFiles = append([]string(nil), res.ChangedFiles...)
					node.Branch = res.Branch
					node.WorktreePath = res.WorktreePath
					node.MissionID = res.MissionID
					// Token/cost/turn fields are set by the normal completion path
					// below (including the estimate when the provider reported no
					// usage); do not overwrite them with possibly-zero result values.
				})
			}()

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

			tracker.update(task.Name, func(node *DAGNodeState) { node.Status = DAGNodeRunning })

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
			okCount := 0
			for a := 0; a < attempts; a++ {
				if ctx.Err() != nil {
					lastRes = SubagentResult{Name: task.Name, Role: task.Role, Err: ctx.Err()}
					break
				}
				subRes, derr := c.dispatchSubagentsDirect(ctx, goal, []SubagentTask{task}, true)
				if derr != nil {
					lastRes = SubagentResult{Name: task.Name, Role: task.Role, Err: derr}
					continue
				}
				if len(subRes) > 0 {
					lastRes = subRes[0]
					okCount = a + 1
					if lastRes.Err == nil {
						break
					}
				}
			}
			if okCount == 0 {
				okCount = attempts
			}

			results[idx] = lastRes
			mu.Lock()
			// Prefer real round usage reported by provider streams; fall back to
			// a deterministic estimate only when the provider reports no usage.
			nodeTokens := lastRes.TokenUsage()
			if nodeTokens == 0 {
				nodeTokens = session.EstimateTokens(task.Task) + session.EstimateTokens(lastRes.Output)
			}
			usedTokens += nodeTokens
			tracker.update(task.Name, func(node *DAGNodeState) {
				node.Tokens = nodeTokens
				node.PromptTokens = lastRes.PromptTokens
				node.CompletionTokens = lastRes.CompletionTokens
				node.CostUSD = lastRes.CostUSD
				node.Turns = lastRes.Turns
				node.Attempts = okCount
			})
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
