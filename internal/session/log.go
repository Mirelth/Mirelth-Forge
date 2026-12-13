package session

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"time"
)

// Session persistence layout (v0.9 P2-1):
//
//	sessions/<id>/events.jsonl   append-only event log (source of truth)
//	sessions/<id>/snapshot.json  periodic full projection, carries a seq marker
//	sessions/<id>.json           legacy single-file format, read-only fallback
//
// Save appends only the delta since the last successful save, so a 1000+ node
// session costs one small line per new node instead of re-serializing the whole
// tree. A torn trailing line (crash mid-write) is ignored on read and truncated
// before the next append.
const (
	logFormatVersion = 1

	eventInit   = "init"
	eventNode   = "node"
	eventBranch = "branch"
	eventHead   = "head"
	eventTitle  = "title"
	eventState  = "state"
	eventUsage  = "usage"
	eventSource = "source"
)

// snapshotEventInterval controls how many appended events accumulate before the
// full projection is rewritten. Snapshots bound load-time replay; the log stays
// the source of truth.
var snapshotEventInterval int64 = 256

// SessionSource records where an imported session came from.
type SessionSource struct {
	Kind       string `json:"kind"`
	OriginalID string `json:"originalId,omitempty"`
	Path       string `json:"path,omitempty"`
	ImportedAt int64  `json:"importedAt,omitempty"`
	StartedAt  int64  `json:"startedAt,omitempty"`
	EndedAt    int64  `json:"endedAt,omitempty"`
}

type sessionEvent struct {
	Seq  int64           `json:"seq"`
	Type string          `json:"type"`
	At   int64           `json:"at,omitempty"`
	Data json.RawMessage `json:"data,omitempty"`
}

type initEvent struct {
	ID            string `json:"id"`
	Title         string `json:"title,omitempty"`
	Cwd           string `json:"cwd,omitempty"`
	CurrentBranch string `json:"currentBranch,omitempty"`
	CreatedAt     int64  `json:"createdAt,omitempty"`
}

type branchEvent struct {
	Name string `json:"name"`
	Head string `json:"head"`
}

type headEvent struct {
	Head          string `json:"head"`
	CurrentBranch string `json:"currentBranch,omitempty"`
}

type titleEvent struct {
	Title string `json:"title"`
}

type usageEvent struct {
	Input  int     `json:"input"`
	Output int     `json:"output"`
	Cost   float64 `json:"costUsd,omitempty"`
}

type snapshotProjection struct {
	Format int   `json:"format"`
	Seq    int64 `json:"seq"`
	Tree   *Tree `json:"tree"`
}

// logJournal tracks what has already been persisted so Save can emit a delta.
// It is process-local bookkeeping and never serialized.
type logJournal struct {
	dir           string
	seq           int64
	snapshotAt    int64
	initialized   bool
	nodes         map[string]bool
	orderLen      int
	nodeCount     int
	branches      map[string]string
	head          string
	currentBranch string
	title         string
	stateJSON     string
	usageInput    int
	usageOutput   int
	costUSD       float64
	sourceJSON    string
}

func sessionDir(dataDir, id string) string {
	return filepath.Join(dataDir, "sessions", id)
}

func sessionEventsPath(dataDir, id string) string {
	return filepath.Join(sessionDir(dataDir, id), "events.jsonl")
}

func sessionSnapshotPath(dataDir, id string) string {
	return filepath.Join(sessionDir(dataDir, id), "snapshot.json")
}

func canonicalStateJSON(st *SessionState) string {
	if st == nil {
		return ""
	}
	raw, err := json.Marshal(st)
	if err != nil {
		return ""
	}
	return string(raw)
}

func canonicalSourceJSON(src *SessionSource) string {
	if src == nil {
		return ""
	}
	raw, err := json.Marshal(src)
	if err != nil {
		return ""
	}
	return string(raw)
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

// saveLogLocked persists the tree under the append-only layout. Callers must
// hold t.mu.
func (t *Tree) saveLogLocked(dataDir string) error {
	dir := sessionDir(dataDir, t.ID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	now := time.Now().UnixMilli()
	t.UpdatedAt = now

	j := t.journal
	if j == nil || j.dir != dir {
		base := readSnapshotSeq(sessionSnapshotPath(dataDir, t.ID))
		if tail := scanTailSeq(sessionEventsPath(dataDir, t.ID)); tail > base {
			base = tail
		}
		j = &logJournal{
			dir:        dir,
			seq:        base,
			snapshotAt: -1,
			nodes:      map[string]bool{},
			branches:   map[string]string{},
		}
		t.journal = j
	}

	events, plan := t.planLogEvents(j, now)
	if err := appendLogEvents(sessionEventsPath(dataDir, t.ID), events); err != nil {
		return err
	}
	plan.commit(j)

	if j.snapshotAt < 0 || j.seq-j.snapshotAt >= snapshotEventInterval {
		if err := writeSnapshot(dir, t, j.seq); err != nil {
			return err
		}
		j.snapshotAt = j.seq
	}
	return nil
}

// logPlan collects the events for one save without mutating the journal, so a
// failed append leaves bookkeeping untouched.
type logPlan struct {
	initialized   bool
	seq           int64
	orderLen      int
	nodeCount     int
	newNodes      []string
	branchUpdates []branchEvent
	head          string
	currentBranch string
	title         string
	stateJSON     string
	usageInput    int
	usageOutput   int
	costUSD       float64
	sourceJSON    string
}

func (p *logPlan) commit(j *logJournal) {
	j.seq = p.seq
	j.initialized = p.initialized
	j.orderLen = p.orderLen
	j.nodeCount = p.nodeCount
	for _, id := range p.newNodes {
		j.nodes[id] = true
	}
	for _, b := range p.branchUpdates {
		j.branches[b.Name] = b.Head
	}
	j.head = p.head
	j.currentBranch = p.currentBranch
	j.title = p.title
	j.stateJSON = p.stateJSON
	j.usageInput = p.usageInput
	j.usageOutput = p.usageOutput
	j.costUSD = p.costUSD
	j.sourceJSON = p.sourceJSON
}

func (t *Tree) planLogEvents(j *logJournal, now int64) ([]sessionEvent, *logPlan) {
	plan := &logPlan{
		initialized:   j.initialized,
		seq:           j.seq,
		orderLen:      j.orderLen,
		nodeCount:     j.nodeCount,
		head:          j.head,
		currentBranch: j.currentBranch,
		title:         j.title,
		stateJSON:     j.stateJSON,
		usageInput:    j.usageInput,
		usageOutput:   j.usageOutput,
		costUSD:       j.costUSD,
		sourceJSON:    j.sourceJSON,
	}
	var events []sessionEvent
	add := func(kind string, payload any) {
		raw, err := json.Marshal(payload)
		if err != nil {
			return
		}
		plan.seq++
		events = append(events, sessionEvent{Seq: plan.seq, Type: kind, At: now, Data: raw})
	}

	if !plan.initialized {
		add(eventInit, initEvent{
			ID:            t.ID,
			Title:         t.Title,
			Cwd:           t.Cwd,
			CurrentBranch: t.CurrentBranch,
			CreatedAt:     t.CreatedAt,
		})
		plan.initialized = true
	}

	nodeSeen := map[string]bool{}
	appendNode := func(n *Node) {
		if n == nil || n.ID == "" || j.nodes[n.ID] || nodeSeen[n.ID] {
			return
		}
		nodeSeen[n.ID] = true
		add(eventNode, n)
		plan.newNodes = append(plan.newNodes, n.ID)
	}
	// Only the tail past the last persisted position is new: appends always grow
	// Order, so this keeps Save O(1) in the number of existing nodes.
	start := j.orderLen
	if start < 0 || start > len(t.Order) {
		start = 0
	}
	plan.orderLen = start
	for i := start; i < len(t.Order); i++ {
		node := t.Nodes[t.Order[i]]
		if node == nil {
			break // keep the cursor so a later save can retry this entry
		}
		appendNode(node)
		plan.orderLen = i + 1
	}
	if len(t.Nodes) != j.nodeCount+len(plan.newNodes) {
		missing := make([]string, 0, len(t.Nodes)-len(nodeSeen))
		for id := range t.Nodes {
			if !j.nodes[id] && !nodeSeen[id] {
				missing = append(missing, id)
			}
		}
		sort.Strings(missing)
		for _, id := range missing {
			appendNode(t.Nodes[id])
		}
	}
	plan.orderLen = len(t.Order)
	plan.nodeCount = len(t.Nodes)

	branchNames := make([]string, 0, len(t.Branches))
	for name := range t.Branches {
		branchNames = append(branchNames, name)
	}
	sort.Strings(branchNames)
	for _, name := range branchNames {
		head := t.Branches[name]
		if j.branches[name] == head {
			continue
		}
		add(eventBranch, branchEvent{Name: name, Head: head})
		plan.branchUpdates = append(plan.branchUpdates, branchEvent{Name: name, Head: head})
	}

	if t.HeadID != j.head || t.CurrentBranch != j.currentBranch {
		add(eventHead, headEvent{Head: t.HeadID, CurrentBranch: t.CurrentBranch})
		plan.head = t.HeadID
		plan.currentBranch = t.CurrentBranch
	}
	if t.Title != j.title {
		add(eventTitle, titleEvent{Title: t.Title})
		plan.title = t.Title
	}

	stateJSON := canonicalStateJSON(t.State)
	if stateJSON != j.stateJSON {
		add(eventState, t.State)
		plan.stateJSON = stateJSON
	}
	if t.UsageInput != j.usageInput || t.UsageOutput != j.usageOutput || t.CostUSD != j.costUSD {
		add(eventUsage, usageEvent{Input: t.UsageInput, Output: t.UsageOutput, Cost: t.CostUSD})
		plan.usageInput = t.UsageInput
		plan.usageOutput = t.UsageOutput
		plan.costUSD = t.CostUSD
	}
	sourceJSON := canonicalSourceJSON(t.Source)
	if sourceJSON != j.sourceJSON {
		add(eventSource, t.Source)
		plan.sourceJSON = sourceJSON
	}
	return events, plan
}

// appendLogEvents repairs a torn trailing line, then appends encoded events.
func appendLogEvents(path string, events []sessionEvent) error {
	if len(events) == 0 {
		return nil
	}
	if _, err := repairLogTail(path); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	w := bufio.NewWriterSize(f, 32*1024)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	var werr error
	for _, ev := range events {
		if werr = enc.Encode(ev); werr != nil {
			break
		}
	}
	if werr == nil {
		werr = w.Flush()
	}
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	return werr
}

// repairLogTail drops a trailing partial line left by a crash. A complete final
// line that merely lacks its newline is preserved by terminating it instead.
func repairLogTail(path string) (int64, error) {
	f, err := os.OpenFile(path, os.O_RDWR, 0o600)
	if os.IsNotExist(err) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return 0, err
	}
	size := info.Size()
	if size == 0 {
		return 0, nil
	}
	last := make([]byte, 1)
	if _, err := f.ReadAt(last, size-1); err != nil {
		return 0, err
	}
	if last[0] == '\n' {
		return 0, nil
	}

	// Find the start of the unterminated tail.
	const chunk = 32 * 1024
	tailStart := int64(0)
	pos := size
	var lastNL int64 = -1
	for pos > 0 && lastNL < 0 {
		start := pos - chunk
		if start < 0 {
			start = 0
		}
		buf := make([]byte, pos-start)
		if _, err := f.ReadAt(buf, start); err != nil && err != io.EOF {
			return 0, err
		}
		if idx := bytes.LastIndexByte(buf, '\n'); idx >= 0 {
			lastNL = start + int64(idx)
		}
		pos = start
	}
	if lastNL >= 0 {
		tailStart = lastNL + 1
	}
	tail := make([]byte, size-tailStart)
	if _, err := f.ReadAt(tail, tailStart); err != nil && err != io.EOF {
		return 0, err
	}
	var ev sessionEvent
	if json.Unmarshal(bytes.TrimSpace(tail), &ev) == nil && ev.Type != "" {
		if _, err := f.WriteAt([]byte("\n"), size); err != nil {
			return 0, err
		}
		return 0, nil
	}
	if err := f.Truncate(tailStart); err != nil {
		return 0, err
	}
	return size - tailStart, nil
}

// readEvents loads log records with Seq greater than afterSeq. A torn trailing
// line is counted but never applied.
func readEvents(path string, afterSeq int64) (events []sessionEvent, dropped int, err error) {
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, err
	}
	terminated := len(raw) == 0 || raw[len(raw)-1] == '\n'
	lines := bytes.Split(raw, []byte("\n"))
	for i, line := range lines {
		trim := bytes.TrimSpace(line)
		if len(trim) == 0 {
			continue
		}
		isLastUnterminated := i == len(lines)-1 && !terminated
		var ev sessionEvent
		if json.Unmarshal(trim, &ev) != nil || ev.Type == "" {
			dropped++
			continue
		}
		if isLastUnterminated {
			// A crash may leave a syntactically valid but incomplete record;
			// keep it only if the sequence number is usable.
			if ev.Seq <= 0 {
				dropped++
				continue
			}
		}
		if ev.Seq <= afterSeq {
			continue
		}
		events = append(events, ev)
	}
	return events, dropped, nil
}

func readSnapshotSeq(path string) int64 {
	raw, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	var proj snapshotProjection
	if err := json.Unmarshal(raw, &proj); err != nil || proj.Tree == nil {
		return 0
	}
	return proj.Seq
}

// scanTailSeq returns the highest event sequence in the last chunk of the log.
func scanTailSeq(path string) int64 {
	f, err := os.Open(path)
	if err != nil {
		return 0
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || info.Size() == 0 {
		return 0
	}
	const window = 64 * 1024
	size := info.Size()
	start := size - window
	if start < 0 {
		start = 0
	}
	buf := make([]byte, size-start)
	if _, err := f.ReadAt(buf, start); err != nil && err != io.EOF {
		return 0
	}
	lines := bytes.Split(buf, []byte("\n"))
	for i := len(lines) - 1; i >= 0; i-- {
		line := bytes.TrimSpace(lines[i])
		if len(line) == 0 {
			continue
		}
		var ev sessionEvent
		if json.Unmarshal(line, &ev) == nil && ev.Seq > 0 {
			return ev.Seq
		}
	}
	return 0
}

func writeSnapshot(dir string, t *Tree, seq int64) error {
	proj := snapshotProjection{Format: logFormatVersion, Seq: seq, Tree: t}
	raw, err := json.Marshal(proj)
	if err != nil {
		return err
	}
	path := filepath.Join(dir, "snapshot.json")
	tmp := fmt.Sprintf("%s.%d.tmp", path, time.Now().UnixNano())
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// loadLogTree restores a session from the append-only layout. ok reports
// whether a log-directory layout exists for id.
func loadLogTree(dataDir, id string) (tree *Tree, ok bool, err error) {
	dir := sessionDir(dataDir, id)
	snapPath := filepath.Join(dir, "snapshot.json")
	evPath := filepath.Join(dir, "events.jsonl")
	snapExists := fileExists(snapPath)
	evExists := fileExists(evPath)
	if !snapExists && !evExists {
		return nil, false, nil
	}

	var snapSeq int64
	if snapExists {
		if raw, rerr := os.ReadFile(snapPath); rerr == nil {
			var proj snapshotProjection
			if json.Unmarshal(raw, &proj) == nil && proj.Tree != nil {
				tree = proj.Tree
				snapSeq = proj.Seq
			}
		}
	}
	restoredFromSnapshot := tree != nil
	if tree == nil {
		tree = &Tree{
			ID:            id,
			CurrentBranch: "main",
			Branches:      map[string]string{},
			Nodes:         map[string]*Node{},
		}
	}

	events, dropped, rerr := readEvents(evPath, snapSeq)
	if rerr != nil {
		return nil, true, rerr
	}
	applied := replayEvents(tree, events)
	_ = dropped
	if !restoredFromSnapshot && applied == 0 && !evExists {
		return nil, true, fmt.Errorf("会话日志不存在：%s", id)
	}
	if !restoredFromSnapshot && applied == 0 && len(events) == 0 {
		return nil, true, fmt.Errorf("会话日志损坏：%s", id)
	}

	if tree.ID == "" {
		tree.ID = id
	}
	if tree.Branches == nil {
		tree.Branches = map[string]string{"main": tree.HeadID}
	}
	if tree.Nodes == nil {
		tree.Nodes = map[string]*Node{}
	}
	tree.seq = maxNodeSeq(tree.Nodes)

	lastSeq := snapSeq
	if n := len(events); n > 0 {
		if events[n-1].Seq > lastSeq {
			lastSeq = events[n-1].Seq
		}
	}
	j := &logJournal{
		dir:           dir,
		seq:           lastSeq,
		snapshotAt:    snapSeq,
		initialized:   true,
		nodes:         make(map[string]bool, len(tree.Nodes)),
		orderLen:      len(tree.Order),
		nodeCount:     len(tree.Nodes),
		branches:      make(map[string]string, len(tree.Branches)),
		head:          tree.HeadID,
		currentBranch: tree.CurrentBranch,
		title:         tree.Title,
		stateJSON:     canonicalStateJSON(tree.State),
		usageInput:    tree.UsageInput,
		usageOutput:   tree.UsageOutput,
		costUSD:       tree.CostUSD,
		sourceJSON:    canonicalSourceJSON(tree.Source),
	}
	for nodeID := range tree.Nodes {
		j.nodes[nodeID] = true
	}
	for name, head := range tree.Branches {
		j.branches[name] = head
	}
	if !snapExists {
		j.snapshotAt = -1
	}
	tree.journal = j
	return tree, true, nil
}

func replayEvents(t *Tree, events []sessionEvent) int {
	if t.Nodes == nil {
		t.Nodes = map[string]*Node{}
	}
	if t.Branches == nil {
		t.Branches = map[string]string{}
	}
	applied := 0
	for _, ev := range events {
		switch ev.Type {
		case eventInit:
			var p initEvent
			if json.Unmarshal(ev.Data, &p) != nil {
				continue
			}
			if t.ID == "" && p.ID != "" {
				t.ID = p.ID
			}
			if t.Title == "" {
				t.Title = p.Title
			}
			if t.Cwd == "" {
				t.Cwd = p.Cwd
			}
			if t.CurrentBranch == "" {
				t.CurrentBranch = p.CurrentBranch
			}
			if t.CreatedAt == 0 {
				t.CreatedAt = p.CreatedAt
			}
		case eventNode:
			var n Node
			if json.Unmarshal(ev.Data, &n) != nil || n.ID == "" {
				continue
			}
			if _, exists := t.Nodes[n.ID]; !exists {
				t.Order = append(t.Order, n.ID)
			}
			node := n
			t.Nodes[node.ID] = &node
		case eventBranch:
			var p branchEvent
			if json.Unmarshal(ev.Data, &p) != nil || p.Name == "" {
				continue
			}
			t.Branches[p.Name] = p.Head
		case eventHead:
			var p headEvent
			if json.Unmarshal(ev.Data, &p) != nil {
				continue
			}
			t.HeadID = p.Head
			if p.CurrentBranch != "" {
				t.CurrentBranch = p.CurrentBranch
			}
		case eventTitle:
			var p titleEvent
			if json.Unmarshal(ev.Data, &p) != nil {
				continue
			}
			t.Title = p.Title
		case eventState:
			if string(bytes.TrimSpace(ev.Data)) == "null" || len(ev.Data) == 0 {
				t.State = nil
			} else {
				var st SessionState
				if json.Unmarshal(ev.Data, &st) != nil {
					continue
				}
				t.State = &st
			}
		case eventUsage:
			var p usageEvent
			if json.Unmarshal(ev.Data, &p) != nil {
				continue
			}
			t.UsageInput, t.UsageOutput, t.CostUSD = p.Input, p.Output, p.Cost
		case eventSource:
			if string(bytes.TrimSpace(ev.Data)) == "null" || len(ev.Data) == 0 {
				t.Source = nil
			} else {
				var src SessionSource
				if json.Unmarshal(ev.Data, &src) != nil {
					continue
				}
				t.Source = &src
			}
		default:
			// Unknown event kinds are ignored so newer writers stay readable.
			continue
		}
		applied++
		if ev.At > t.UpdatedAt {
			t.UpdatedAt = ev.At
		}
	}
	return applied
}

func maxNodeSeq(nodes map[string]*Node) int {
	maxSeq := len(nodes)
	for id := range nodes {
		if len(id) < 2 || id[0] != 'n' {
			continue
		}
		if n, err := strconv.Atoi(id[1:]); err == nil && n > maxSeq {
			maxSeq = n
		}
	}
	return maxSeq
}
