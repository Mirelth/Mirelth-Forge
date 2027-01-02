package session

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ToolCall records one structured model tool invocation attached to an
// assistant turn. Arguments is the raw JSON argument object as a string so it
// round-trips through events.jsonl without losing malformed input.
type ToolCall struct {
	ID        string `json:"id,omitempty"`
	Name      string `json:"name"`
	Arguments string `json:"arguments,omitempty"`
	StartedAt int64  `json:"startedAt,omitempty"`
}

// ToolResult records the outcome of one ToolCall. Large outputs may be stored
// in OutputStore; OutputRef keeps the reference while Content carries a bounded
// summary/preview, and Truncated flags that the preview was shortened.
type ToolResult struct {
	CallID     string `json:"call_id,omitempty"`
	Name       string `json:"name,omitempty"`
	Content    string `json:"content,omitempty"`
	OutputRef  string `json:"outputRef,omitempty"`
	Truncated  bool   `json:"truncated,omitempty"`
	IsError    bool   `json:"isError,omitempty"`
	ErrorCode  string `json:"errorCode,omitempty"`
	DurationMs int64  `json:"durationMs,omitempty"`
}

// NodeUsage captures per-turn token accounting and cost.
type NodeUsage struct {
	InputTokens         int     `json:"inputTokens,omitempty"`
	OutputTokens        int     `json:"outputTokens,omitempty"`
	CacheReadTokens     int     `json:"cacheReadTokens,omitempty"`
	CacheCreationTokens int     `json:"cacheCreationTokens,omitempty"`
	CostUSD             float64 `json:"costUsd,omitempty"`
}

type Node struct {
	ID          string         `json:"id"`
	ParentID    string         `json:"parentId,omitempty"`
	Branch      string         `json:"branch"`
	Role        string         `json:"role"` // user | assistant | tool | info
	Content     string         `json:"content"`
	Reasoning   string         `json:"reasoning,omitempty"`
	SnapshotID  int            `json:"snapshotId,omitempty"`
	Images      []string       `json:"images,omitempty"`
	CreatedAt   int64          `json:"createdAt"`
	ToolCalls   []ToolCall     `json:"toolCalls,omitempty"`
	ToolResults []ToolResult   `json:"toolResults,omitempty"`
	Usage       *NodeUsage     `json:"usage,omitempty"`
	Model       string         `json:"model,omitempty"`
	ModelParams map[string]any `json:"modelParams,omitempty"`
}

// SavedTodo persists a session todo checklist item across /resume.
type SavedTodo struct {
	ID      string `json:"id,omitempty"`
	Content string `json:"content"`
	Status  string `json:"status"`
}

// SessionState persists runtime session state (mode, todos, offloaded tool
// output map, taint status) alongside the conversation Tree.
type SessionState struct {
	Mode        string            `json:"mode,omitempty"`
	Todos       []SavedTodo       `json:"todos,omitempty"`
	OutputFiles map[string]string `json:"outputFiles,omitempty"`
	Tainted     bool              `json:"tainted,omitempty"`
	TaintSource string            `json:"taintSource,omitempty"`
}

type Tree struct {
	mu            sync.Mutex
	ID            string            `json:"id"`
	Title         string            `json:"title"`
	Cwd           string            `json:"cwd"`
	CurrentBranch string            `json:"currentBranch"`
	HeadID        string            `json:"headId,omitempty"`
	Branches      map[string]string `json:"branches"`
	Nodes         map[string]*Node  `json:"nodes"`
	Order         []string          `json:"order"`
	State         *SessionState     `json:"state,omitempty"`
	UsageInput    int               `json:"usageInput"`
	UsageOutput   int               `json:"usageOutput"`
	CostUSD       float64           `json:"costUsd,omitempty"`
	CreatedAt     int64             `json:"createdAt"`
	UpdatedAt     int64             `json:"updatedAt"`
	// Source is set for sessions imported from an external agent transcript.
	Source *SessionSource `json:"source,omitempty"`
	seq    int
	// journal tracks the append-only event log so Save only writes the delta.
	journal *logJournal
}

// SessionSummary is a lightweight descriptor returned by ListSessions for --resume / /resume.
type SessionSummary struct {
	ID            string `json:"id"`
	Title         string `json:"title"`
	Cwd           string `json:"cwd"`
	CurrentBranch string `json:"currentBranch"`
	NodeCount     int    `json:"nodeCount"`
	UpdatedAt     int64  `json:"updatedAt"`
	// Source marks sessions imported from an external agent transcript.
	Source string `json:"source,omitempty"`
	// Snippet carries a matched excerpt for SearchSessions; it is not persisted.
	Snippet string `json:"snippet,omitempty"`
}

// EstimateTokens provides a fast, CJK-aware token estimate for context budgeting.
func EstimateTokens(text string) int {
	if text == "" {
		return 0
	}
	var cjk, other int
	for _, r := range text {
		if (r >= 0x4E00 && r <= 0x9FFF) || (r >= 0x3000 && r <= 0x303F) || (r >= 0xFF00 && r <= 0xFFEF) {
			cjk++
		} else {
			other++
		}
	}
	est := (cjk*3)/2 + (other+3)/4
	if est < 1 {
		return 1
	}
	return est
}

// RecordUsage accumulates real token usage and USD cost onto the session tree.
func (t *Tree) RecordUsage(inputTokens, outputTokens int, costUSD float64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if inputTokens > 0 {
		t.UsageInput += inputTokens
	}
	if outputTokens > 0 {
		t.UsageOutput += outputTokens
	}
	if costUSD > 0 {
		t.CostUSD += costUSD
	}
	t.UpdatedAt = time.Now().UnixMilli()
}

// SetState stores a copy of runtime SessionState onto the Tree.
func (t *Tree) SetState(st SessionState) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	cp := SessionState{
		Mode:        st.Mode,
		Tainted:     st.Tainted,
		TaintSource: st.TaintSource,
	}
	if len(st.Todos) > 0 {
		cp.Todos = append([]SavedTodo(nil), st.Todos...)
	}
	if len(st.OutputFiles) > 0 {
		cp.OutputFiles = make(map[string]string, len(st.OutputFiles))
		for k, v := range st.OutputFiles {
			cp.OutputFiles[k] = v
		}
	}
	t.State = &cp
	t.UpdatedAt = time.Now().UnixMilli()
}

// SetCwd retargets the session's working directory. The change persists as a
// cwd journal event on the next Save, so session/list cwd filtering sees it
// even when no node was appended since.
func (t *Tree) SetCwd(cwd string) {
	if t == nil {
		return
	}
	cwd = strings.TrimSpace(cwd)
	if cwd == "" {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.Cwd = cwd
	t.UpdatedAt = time.Now().UnixMilli()
}

// GetState safely returns a copy of persisted SessionState, if any.
func (t *Tree) GetState() (SessionState, bool) {
	if t == nil {
		return SessionState{}, false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.State == nil {
		return SessionState{}, false
	}
	cp := SessionState{
		Mode:        t.State.Mode,
		Tainted:     t.State.Tainted,
		TaintSource: t.State.TaintSource,
	}
	if len(t.State.Todos) > 0 {
		cp.Todos = append([]SavedTodo(nil), t.State.Todos...)
	}
	if len(t.State.OutputFiles) > 0 {
		cp.OutputFiles = make(map[string]string, len(t.State.OutputFiles))
		for k, v := range t.State.OutputFiles {
			cp.OutputFiles[k] = v
		}
	}
	return cp, true
}

// SnapshotMeta safely returns the current session ID, active branch, and head ID.
func (t *Tree) SnapshotMeta() (id, branch, head string) {
	if t == nil {
		return "", "", ""
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.ID, t.CurrentBranch, t.HeadID
}

// Branch safely returns the active branch name.
func (t *Tree) Branch() string {
	if t == nil {
		return ""
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.CurrentBranch
}

// NodeCount safely returns the total node count in the session tree.
func (t *Tree) NodeCount() int {
	if t == nil {
		return 0
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.Nodes)
}

// UsageTotals safely returns accumulated token counts and USD cost.
func (t *Tree) UsageTotals() (inputTokens, outputTokens int, costUSD float64) {
	if t == nil {
		return 0, 0, 0
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.UsageInput, t.UsageOutput, t.CostUSD
}

// ActiveContextPath returns the active conversation nodes from the most recent
// compaction summary (inclusive) up to HeadID. If no summary exists, it returns
// the full ActivePath.
func (t *Tree) ActiveContextPath() []*Node {
	t.mu.Lock()
	defer t.mu.Unlock()
	var path []*Node
	seen := map[string]bool{}
	cur := t.HeadID
	for cur != "" && !seen[cur] {
		seen[cur] = true
		n := t.Nodes[cur]
		if n == nil {
			break
		}
		path = append(path, n)
		if n.Role == "summary" {
			break
		}
		cur = n.ParentID
	}
	for i, j := 0, len(path)-1; i < j; i, j = i+1, j-1 {
		path[i], path[j] = path[j], path[i]
	}
	return path
}

// EstimatedContextTokens returns the estimated token footprint of ActiveContextPath.
func (t *Tree) EstimatedContextTokens() int {
	nodes := t.ActiveContextPath()
	total := 0
	for _, n := range nodes {
		total += EstimateTokens(n.Content) + 8
	}
	return total
}

// Compact archives the current HEAD under a `pre-compact-<n>` branch, appends a
// semantic `summary` checkpoint node, and re-attaches the last `keepRecent` nodes
// so subsequent turns start cleanly from the summary + recent tail without losing history.
func cloneNode(src *Node, id, parentID, branch string) *Node {
	n := &Node{
		ID:         id,
		ParentID:   parentID,
		Branch:     branch,
		Role:       src.Role,
		Content:    src.Content,
		Reasoning:  src.Reasoning,
		SnapshotID: src.SnapshotID,
		CreatedAt:  src.CreatedAt,
		Model:      src.Model,
	}
	if n.CreatedAt == 0 {
		n.CreatedAt = time.Now().UnixMilli()
	}
	if len(src.Images) > 0 {
		n.Images = append([]string(nil), src.Images...)
	}
	if len(src.ToolCalls) > 0 {
		n.ToolCalls = append([]ToolCall(nil), src.ToolCalls...)
	}
	if len(src.ToolResults) > 0 {
		n.ToolResults = append([]ToolResult(nil), src.ToolResults...)
	}
	if src.Usage != nil {
		u := *src.Usage
		n.Usage = &u
	}
	if len(src.ModelParams) > 0 {
		mp := make(map[string]any, len(src.ModelParams))
		for k, v := range src.ModelParams {
			mp[k] = v
		}
		n.ModelParams = mp
	}
	return n
}

func (t *Tree) Compact(summary string, keepRecent int) (*Node, int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	summary = strings.TrimSpace(summary)
	if summary == "" {
		return nil, 0
	}
	if keepRecent < 0 {
		keepRecent = 0
	}
	// Collect current context path (up to previous summary if any)
	var path []*Node
	seen := map[string]bool{}
	cur := t.HeadID
	for cur != "" && !seen[cur] {
		seen[cur] = true
		n := t.Nodes[cur]
		if n == nil {
			break
		}
		path = append(path, n)
		if n.Role == "summary" {
			break
		}
		cur = n.ParentID
	}
	for i, j := 0, len(path)-1; i < j; i, j = i+1, j-1 {
		path[i], path[j] = path[j], path[i]
	}
	if len(path) == 0 {
		return nil, 0
	}
	if keepRecent > len(path)-1 {
		keepRecent = max(0, len(path)-1)
	}
	compactedCount := len(path) - keepRecent

	// Archive pre-compaction head so history is always recoverable via /checkout
	if t.Branches == nil {
		t.Branches = map[string]string{}
	}
	archiveBase := fmt.Sprintf("pre-compact-%d", len(t.Nodes))
	archiveName := archiveBase
	for i := 1; ; i++ {
		if _, exists := t.Branches[archiveName]; !exists {
			break
		}
		archiveName = fmt.Sprintf("%s-%d", archiveBase, i)
	}
	if t.HeadID != "" {
		t.Branches[archiveName] = t.HeadID
	}

	nextNode := func(parentID, role, content, reasoning string, snapID int, images []string) *Node {
		t.seq++
		id := fmt.Sprintf("n%d", t.seq)
		for t.Nodes[id] != nil {
			t.seq++
			id = fmt.Sprintf("n%d", t.seq)
		}
		n := &Node{
			ID:         id,
			ParentID:   parentID,
			Branch:     t.CurrentBranch,
			Role:       role,
			Content:    content,
			Reasoning:  reasoning,
			SnapshotID: snapID,
			Images:     append([]string(nil), images...),
			CreatedAt:  time.Now().UnixMilli(),
		}
		t.Nodes[id] = n
		t.Order = append(t.Order, id)
		return n
	}

	sumNode := nextNode(t.HeadID, "summary", summary, "", 0, nil)
	head := sumNode.ID
	if keepRecent > 0 {
		for _, tail := range path[len(path)-keepRecent:] {
			t.seq++
			id := fmt.Sprintf("n%d", t.seq)
			for t.Nodes[id] != nil {
				t.seq++
				id = fmt.Sprintf("n%d", t.seq)
			}
			cloned := cloneNode(tail, id, head, t.CurrentBranch)
			t.Nodes[id] = cloned
			t.Order = append(t.Order, id)
			head = cloned.ID
		}
	}
	t.HeadID = head
	t.Branches[t.CurrentBranch] = head
	t.UpdatedAt = time.Now().UnixMilli()
	return sumNode, compactedCount
}

func newID() string {
	var b [3]byte
	_, _ = rand.Read(b[:])
	return strconv.FormatInt(time.Now().UnixMilli(), 36) + "-" + hex.EncodeToString(b[:])
}

func IsValidID(id string) bool {
	if id == "" || id == "." || id == ".." || strings.Contains(id, "..") {
		return false
	}
	return !strings.ContainsAny(id, `/\`)
}

func NewTree(cwd string) *Tree {
	now := time.Now().UnixMilli()
	return &Tree{
		ID:            newID(),
		Title:         "新会话",
		Cwd:           cwd,
		CurrentBranch: "main",
		Branches:      map[string]string{"main": ""},
		Nodes:         map[string]*Node{},
		CreatedAt:     now,
		UpdatedAt:     now,
	}
}

func (t *Tree) Append(role, content, reasoning string, snapshotID int, images ...string) *Node {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.seq++
	id := fmt.Sprintf("n%d", t.seq)
	for t.Nodes[id] != nil {
		t.seq++
		id = fmt.Sprintf("n%d", t.seq)
	}
	n := &Node{
		ID:         id,
		ParentID:   t.HeadID,
		Branch:     t.CurrentBranch,
		Role:       role,
		Content:    content,
		Reasoning:  reasoning,
		SnapshotID: snapshotID,
		Images:     images,
		CreatedAt:  time.Now().UnixMilli(),
	}
	t.Nodes[id] = n
	t.Order = append(t.Order, id)
	t.HeadID = id
	if t.Branches == nil {
		t.Branches = map[string]string{}
	}
	t.Branches[t.CurrentBranch] = id
	if role == "user" && t.Title == "新会话" && strings.TrimSpace(content) != "" {
		line := strings.Join(strings.Fields(content), " ")
		if len([]rune(line)) > 40 {
			t.Title = string([]rune(line)[:40]) + "…"
		} else {
			t.Title = line
		}
	}
	t.UpdatedAt = time.Now().UnixMilli()
	return n
}

func (t *Tree) ActivePath() []*Node {
	t.mu.Lock()
	defer t.mu.Unlock()
	var path []*Node
	seen := map[string]bool{}
	cur := t.HeadID
	for cur != "" && !seen[cur] {
		seen[cur] = true
		n := t.Nodes[cur]
		if n == nil {
			break
		}
		path = append(path, n)
		cur = n.ParentID
	}
	for i, j := 0, len(path)-1; i < j; i, j = i+1, j-1 {
		path[i], path[j] = path[j], path[i]
	}
	return path
}

func (t *Tree) Fork(branchName, fromNodeID string) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	branchName = strings.TrimSpace(branchName)
	if branchName == "" {
		return fmt.Errorf("分支名不能为空")
	}
	if _, exists := t.Branches[branchName]; exists {
		return fmt.Errorf("分支已存在：%s", branchName)
	}
	target := fromNodeID
	if target == "" {
		target = t.HeadID
	}
	if target != "" && t.Nodes[target] == nil {
		return fmt.Errorf("节点不存在：%s", target)
	}
	t.Branches[branchName] = target
	t.CurrentBranch = branchName
	t.HeadID = target
	t.UpdatedAt = time.Now().UnixMilli()
	return nil
}

// CloneActiveToNewSession creates an independent saved-ready session Tree
// containing a copy of the active path from root to HeadID.
func (t *Tree) CloneActiveToNewSession(cwd string) *Tree {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := time.Now().UnixMilli()
	if strings.TrimSpace(cwd) == "" {
		cwd = t.Cwd
	}
	cloned := &Tree{
		ID:            newID(),
		Title:         t.Title,
		Cwd:           cwd,
		CurrentBranch: "main",
		Branches:      map[string]string{"main": ""},
		Nodes:         map[string]*Node{},
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	var path []*Node
	seen := map[string]bool{}
	cur := t.HeadID
	for cur != "" && !seen[cur] {
		seen[cur] = true
		n := t.Nodes[cur]
		if n == nil {
			break
		}
		path = append(path, n)
		cur = n.ParentID
	}
	for i, j := 0, len(path)-1; i < j; i, j = i+1, j-1 {
		path[i], path[j] = path[j], path[i]
	}
	prev := ""
	for i, n := range path {
		id := fmt.Sprintf("n%d", i+1)
		cloned.Nodes[id] = cloneNode(n, id, prev, "main")
		cloned.Order = append(cloned.Order, id)
		prev = id
	}
	cloned.seq = len(path)
	cloned.HeadID = prev
	cloned.Branches["main"] = prev
	if t.State != nil {
		st := *t.State
		if len(t.State.Todos) > 0 {
			st.Todos = append([]SavedTodo(nil), t.State.Todos...)
		}
		if len(t.State.OutputFiles) > 0 {
			st.OutputFiles = make(map[string]string, len(t.State.OutputFiles))
			for k, v := range t.State.OutputFiles {
				st.OutputFiles[k] = v
			}
		}
		cloned.State = &st
	}
	return cloned
}

func (t *Tree) Checkout(target string) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if head, ok := t.Branches[target]; ok {
		t.CurrentBranch = target
		t.HeadID = head
		t.UpdatedAt = time.Now().UnixMilli()
		return nil
	}
	if n := t.Nodes[target]; n != nil {
		// Preserve the previous branch tip in an archive branch so checking out
		// an ancestor node never silently orphans descendant turns.
		if prevHead := t.Branches[n.Branch]; prevHead != "" && prevHead != n.ID {
			archiveBase := fmt.Sprintf("archive-%s-%s", n.Branch, n.ID)
			archiveName := archiveBase
			for i := 1; ; i++ {
				if _, exists := t.Branches[archiveName]; !exists {
					break
				}
				archiveName = fmt.Sprintf("%s-%d", archiveBase, i)
			}
			t.Branches[archiveName] = prevHead
		}
		t.CurrentBranch = n.Branch
		t.HeadID = n.ID
		t.Branches[n.Branch] = n.ID
		t.UpdatedAt = time.Now().UnixMilli()
		return nil
	}
	return fmt.Errorf("未找到分支或节点：%s", target)
}

// RollbackToSnapshot rewinds the active conversation head to right before the node
// that produced snapshotID (forking off an archive branch first if desired is preserved via Branches/Nodes).
func (t *Tree) RollbackToSnapshot(snapshotID int) (string, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if snapshotID <= 0 {
		return "", fmt.Errorf("无效快照编号")
	}
	var match *Node
	// Walk active path from Head backwards first
	cur := t.HeadID
	seen := map[string]bool{}
	for cur != "" && !seen[cur] {
		seen[cur] = true
		n := t.Nodes[cur]
		if n == nil {
			break
		}
		if n.SnapshotID == snapshotID {
			match = n
			break
		}
		cur = n.ParentID
	}
	if match == nil {
		for _, id := range t.Order {
			if n := t.Nodes[id]; n != nil && n.SnapshotID == snapshotID {
				match = n
				break
			}
		}
	}
	if match == nil {
		return "", fmt.Errorf("会话树中未关联快照 #%d", snapshotID)
	}
	// Preserve old head in an archive branch so nothing is ever lost
	if t.HeadID != "" && t.HeadID != match.ParentID {
		archive := fmt.Sprintf("undo-%d", snapshotID)
		if _, exists := t.Branches[archive]; !exists {
			t.Branches[archive] = t.HeadID
		}
	}
	t.HeadID = match.ParentID
	t.Branches[t.CurrentBranch] = match.ParentID
	t.UpdatedAt = time.Now().UnixMilli()
	return match.ParentID, nil
}

func (t *Tree) RenderTree() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.Nodes) == 0 {
		return fmt.Sprintf("分支 %s（空会话）", t.CurrentBranch)
	}
	children := map[string][]*Node{}
	var roots []*Node
	for _, id := range t.Order {
		n := t.Nodes[id]
		if n == nil {
			continue
		}
		if n.ParentID == "" {
			roots = append(roots, n)
		} else {
			children[n.ParentID] = append(children[n.ParentID], n)
		}
	}
	branchAt := map[string][]string{}
	for b, nid := range t.Branches {
		branchAt[nid] = append(branchAt[nid], b)
	}
	for k := range branchAt {
		sort.Strings(branchAt[k])
	}

	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("当前分支: %s  HEAD: %s\n", t.CurrentBranch, t.HeadID))
	var walk func(n *Node, prefix string, last bool)
	walk = func(n *Node, prefix string, last bool) {
		conn := "├─ "
		nextPrefix := prefix + "│  "
		if last {
			conn = "└─ "
			nextPrefix = prefix + "   "
		}
		preview := strings.Join(strings.Fields(n.Content), " ")
		if len([]rune(preview)) > 36 {
			preview = string([]rune(preview)[:36]) + "…"
		}
		tags := ""
		if n.SnapshotID > 0 {
			tags += fmt.Sprintf(" [snap #%d]", n.SnapshotID)
		}
		if bs := branchAt[n.ID]; len(bs) > 0 {
			tags += fmt.Sprintf(" (%s)", strings.Join(bs, ","))
		}
		if n.ID == t.HeadID {
			tags += " <- HEAD"
		}
		sb.WriteString(fmt.Sprintf("%s%s%s [%s]%s %s\n", prefix, conn, n.ID, n.Role, tags, preview))
		kids := children[n.ID]
		for i, k := range kids {
			walk(k, nextPrefix, i == len(kids)-1)
		}
	}
	for i, r := range roots {
		walk(r, "", i == len(roots)-1)
	}
	return strings.TrimRight(sb.String(), "\n")
}

// Save persists the tree as an append-only event log plus a periodic snapshot
// projection (sessions/<id>/). A legacy sessions/<id>.json is still read by
// Load and is migrated to the new layout by the next Save; the legacy file is
// left untouched as a read-only fallback.
func (t *Tree) Save(dataDir string) error {
	if !IsValidID(t.ID) {
		return fmt.Errorf("无效会话 id：%s", t.ID)
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.saveLogLocked(dataDir)
}

// Load restores a session, preferring the append-only log layout and falling
// back to the legacy single-file JSON.
func Load(dataDir, id string) (*Tree, error) {
	if !IsValidID(id) {
		return nil, fmt.Errorf("无效会话 id：%s", id)
	}
	if tree, ok, err := loadLogTree(dataDir, id); ok {
		if err != nil {
			return nil, err
		}
		return tree, nil
	}
	raw, err := os.ReadFile(filepath.Join(dataDir, "sessions", id+".json"))
	if err != nil {
		return nil, err
	}
	var t Tree
	if err := json.Unmarshal(raw, &t); err != nil {
		return nil, err
	}
	if t.Branches == nil {
		t.Branches = map[string]string{"main": t.HeadID}
	}
	if t.Nodes == nil {
		t.Nodes = map[string]*Node{}
	}
	t.seq = maxNodeSeq(t.Nodes)
	return &t, nil
}

// ListSessions enumerates saved sessions sorted newest-first. If cwdFilter is
// non-empty, only sessions matching that working directory (case-insensitive on
// Windows via filepath.Clean) are returned.
func ListSessions(dataDir, cwdFilter string, limit int) ([]SessionSummary, error) {
	entries, err := listStoredSessions(dataDir)
	if err != nil {
		return nil, err
	}
	normFilter := ""
	if strings.TrimSpace(cwdFilter) != "" {
		normFilter = filepath.Clean(cwdFilter)
	}
	var out []SessionSummary
	for _, entry := range entries {
		summary, _, ok := loadSessionSummaryAndText(dataDir, entry)
		if !ok {
			continue
		}
		if normFilter != "" && !strings.EqualFold(filepath.Clean(summary.Cwd), normFilter) {
			continue
		}
		out = append(out, summary)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].UpdatedAt > out[j].UpdatedAt
	})
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// LatestSession loads the most recently updated saved session for cwd (or any
// cwd if none match cwd).
func LatestSession(dataDir, cwd string) (*Tree, error) {
	list, err := ListSessions(dataDir, cwd, 1)
	if err != nil {
		return nil, err
	}
	if len(list) == 0 && cwd != "" {
		list, err = ListSessions(dataDir, "", 1)
		if err != nil {
			return nil, err
		}
	}
	if len(list) == 0 {
		return nil, fmt.Errorf("未找到可恢复的历史会话")
	}
	return Load(dataDir, list[0].ID)
}
