package session

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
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
// tree. Every Save batch ends with a commit record; Load applies events only up
// to the last complete commit, so a crash that persisted just part of a batch
// never leaves an orphaned node or a stale HEAD. A torn trailing line is
// ignored on read and truncated before the next append.
const (
	logFormatVersion = 2

	eventInit   = "init"
	eventNode   = "node"
	eventBranch = "branch"
	eventHead   = "head"
	eventTitle  = "title"
	eventCwd    = "cwd"
	eventState  = "state"
	eventUsage  = "usage"
	eventSource = "source"
	eventCommit = "commit"
)

var (
	// ErrSessionChanged reports that the on-disk log moved past the journal base
	// (another process or Tree handle saved this session). Callers must Load the
	// session again instead of overwriting the other writer's events.
	ErrSessionChanged = errors.New("会话已被其他进程修改，请重新加载后再保存")
	// ErrNodeConflict reports that a node id about to be persisted is already part
	// of the committed history.
	ErrNodeConflict = errors.New("会话节点 ID 冲突，请重新加载后再保存")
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

// cwdEvent records a working-directory retarget after the session was first
// saved (the init event's cwd is immutable once written).
type cwdEvent struct {
	Cwd string `json:"cwd"`
}

type usageEvent struct {
	Input  int     `json:"input"`
	Output int     `json:"output"`
	Cost   float64 `json:"costUsd,omitempty"`
}

// commitEvent marks the end of one Save batch. Its own Seq is the high-water
// mark; From/To describe the events the batch covered for diagnostics.
type commitEvent struct {
	From int64 `json:"from"`
	To   int64 `json:"to"`
}

// logTailState summarizes the last committed batch of an events file without
// reading the whole log.
type logTailState struct {
	tailSeq   int64 // highest syntactically valid event seq
	commitSeq int64 // seq of the last commit record (0 when none)
	commitEnd int64 // byte offset just past the last commit line
	hasCommit bool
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
	traceFP       map[string]string
	orderLen      int
	nodeCount     int
	branches      map[string]string
	head          string
	currentBranch string
	title         string
	cwd           string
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

// nodeTraceFingerprint returns a stable fingerprint of the structured trace
// fields of a node, or "" when the node carries none.
func nodeTraceFingerprint(n *Node) string {
	if n == nil {
		return ""
	}
	if len(n.ToolCalls) == 0 && len(n.ToolResults) == 0 && n.Usage == nil &&
		n.Model == "" && len(n.ModelParams) == 0 {
		return ""
	}
	raw, err := json.Marshal(struct {
		Calls   []ToolCall     `json:"c"`
		Results []ToolResult   `json:"r"`
		Usage   *NodeUsage     `json:"u"`
		Model   string         `json:"m"`
		Params  map[string]any `json:"p"`
	}{n.ToolCalls, n.ToolResults, n.Usage, n.Model, n.ModelParams})
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:8])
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
	unlock, err := lockSessionDir(dir)
	if err != nil {
		return err
	}
	defer unlock()
	now := time.Now().UnixMilli()
	t.UpdatedAt = now

	evPath := sessionEventsPath(dataDir, t.ID)
	snapPath := sessionSnapshotPath(dataDir, t.ID)
	tail, err := scanLogTail(evPath)
	if err != nil {
		return err
	}

	j := t.journal
	truncateTo := int64(-1)
	if j == nil || j.dir != dir {
		if tail.hasCommit {
			// This handle is not backed by the session's committed log (e.g. it was
			// loaded from legacy <id>.json while another process migrated it).
			// Re-emitting the whole tree would overwrite the other writer's nodes.
			return fmt.Errorf("%w（目标目录已存在提交日志，请先加载该会话）", ErrSessionChanged)
		}
		base := readSnapshotSeq(snapPath)
		if tail.tailSeq > base {
			base = tail.tailSeq
		}
		j = &logJournal{
			dir:        dir,
			seq:        base,
			snapshotAt: -1,
			nodes:      map[string]bool{},
			traceFP:    map[string]string{},
			branches:   map[string]string{},
		}
		t.journal = j
		truncateTo = tail.commitEnd
	} else if tail.hasCommit {
		if tail.commitSeq != j.seq {
			return fmt.Errorf("%w（磁盘 %d，内存 %d）", ErrSessionChanged, tail.commitSeq, j.seq)
		}
		// Drop an uncommitted prefix left by a crashed writer before reusing seq.
		truncateTo = tail.commitEnd
	} else if tail.tailSeq != j.seq {
		// A snapshot-only session has no events file to compare against.
		if !(tail.tailSeq == 0 && readSnapshotSeq(snapPath) == j.seq) {
			return fmt.Errorf("%w（磁盘 %d，内存 %d）", ErrSessionChanged, tail.tailSeq, j.seq)
		}
	}

	events, plan := t.planLogEvents(j, now)
	if plan.nodeConflict != "" {
		return fmt.Errorf("%w：%s", ErrNodeConflict, plan.nodeConflict)
	}
	if len(events) > 0 {
		commitSeq, appendErr := appendLogBatch(evPath, events, truncateTo, now)
		if appendErr != nil {
			return appendErr
		}
		plan.seq = commitSeq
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
	traceUpdates  map[string]string
	branchUpdates []branchEvent
	head          string
	currentBranch string
	title         string
	cwd           string
	stateJSON     string
	usageInput    int
	usageOutput   int
	costUSD       float64
	sourceJSON    string
	nodeConflict  string
}

func (p *logPlan) commit(j *logJournal) {
	j.seq = p.seq
	j.initialized = p.initialized
	j.orderLen = p.orderLen
	j.nodeCount = p.nodeCount
	for _, id := range p.newNodes {
		j.nodes[id] = true
	}
	if j.traceFP == nil {
		j.traceFP = map[string]string{}
	}
	for id, fp := range p.traceUpdates {
		if fp == "" {
			delete(j.traceFP, id)
		} else {
			j.traceFP[id] = fp
		}
	}
	for _, b := range p.branchUpdates {
		j.branches[b.Name] = b.Head
	}
	j.head = p.head
	j.currentBranch = p.currentBranch
	j.title = p.title
	j.cwd = p.cwd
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
		cwd:           j.cwd,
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
		plan.cwd = t.Cwd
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
	stoppedEarly := false
	for i := start; i < len(t.Order); i++ {
		id := t.Order[i]
		node := t.Nodes[id]
		if node == nil {
			stoppedEarly = true
			break // keep the cursor so a later save can retry this entry
		}
		if j.nodes[id] {
			// A fresh in-memory node whose id is already committed means another
			// writer advanced the log under us: refuse instead of dropping it.
			plan.nodeConflict = id
			stoppedEarly = true
			break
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
	if !stoppedEarly {
		plan.orderLen = len(t.Order)
	}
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

	// Re-emit nodes whose structured tool trace / usage was attached after the
	// node was first persisted (events.jsonl carries node snapshots by id).
	plan.traceUpdates = map[string]string{}
	for _, id := range t.Order {
		n := t.Nodes[id]
		if n == nil {
			continue
		}
		fp := nodeTraceFingerprint(n)
		prev := j.traceFP[id]
		if nodeSeen[id] {
			// Newly emitted in this batch: record its fingerprint for later saves.
			if fp != "" {
				plan.traceUpdates[id] = fp
			}
			continue
		}
		if fp == prev {
			continue
		}
		if fp == "" {
			// Nothing structured to persist for a plain node.
			continue
		}
		add(eventNode, n)
		plan.traceUpdates[id] = fp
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

	if t.Cwd != plan.cwd {
		add(eventCwd, cwdEvent{Cwd: t.Cwd})
		plan.cwd = t.Cwd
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

// appendLogBatch truncates any uncommitted suffix, repairs a torn trailing
// line, then appends the batch followed by a commit record. It returns the
// commit seq, which becomes the new journal base.
func appendLogBatch(path string, events []sessionEvent, truncateTo int64, now int64) (int64, error) {
	if len(events) == 0 {
		return 0, nil
	}
	if truncateTo >= 0 {
		if err := truncateLog(path, truncateTo); err != nil {
			return 0, err
		}
	}
	if _, err := repairLogTail(path); err != nil {
		return 0, err
	}
	first, last := events[0].Seq, events[len(events)-1].Seq
	commit := sessionEvent{Seq: last + 1, Type: eventCommit, At: now}
	raw, err := json.Marshal(commitEvent{From: first, To: last})
	if err != nil {
		return 0, err
	}
	commit.Data = raw

	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return 0, err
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
		werr = enc.Encode(commit)
	}
	if werr == nil {
		werr = w.Flush()
	}
	if werr == nil {
		werr = f.Sync()
	}
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		return 0, werr
	}
	return commit.Seq, nil
}

func truncateLog(path string, size int64) error {
	info, err := os.Stat(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if info.Size() <= size {
		return nil
	}
	return os.Truncate(path, size)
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

// scanLogTail inspects the tail of the events file to find the last commit
// record and its end offset, without reading the whole log. It grows the scanned
// window backwards only when the tail does not contain a commit (old-format logs
// or very large uncommitted prefixes).
func scanLogTail(path string) (logTailState, error) {
	var st logTailState
	f, err := os.Open(path)
	if os.IsNotExist(err) {
		return st, nil
	}
	if err != nil {
		return st, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return st, err
	}
	size := info.Size()
	if size == 0 {
		return st, nil
	}

	window := int64(64 * 1024)
	for {
		start := size - window
		if start < 0 {
			start = 0
		}
		buf := make([]byte, size-start)
		if _, err := f.ReadAt(buf, start); err != nil && err != io.EOF {
			return st, err
		}
		lines := bytes.Split(buf, []byte("\n"))
		offsets := make([]int64, len(lines))
		offset := start
		for i, line := range lines {
			offsets[i] = offset
			offset += int64(len(line)) + 1 // account for the separating newline
		}
		for i := len(lines) - 1; i >= 0; i-- {
			line := bytes.TrimSpace(lines[i])
			if len(line) == 0 {
				continue
			}
			var ev sessionEvent
			if json.Unmarshal(line, &ev) != nil || ev.Type == "" || ev.Seq <= 0 {
				continue
			}
			if st.tailSeq == 0 {
				st.tailSeq = ev.Seq
			}
			if ev.Type == eventCommit && !st.hasCommit {
				st.hasCommit = true
				st.commitSeq = ev.Seq
				end := offsets[i] + int64(len(lines[i]))
				if i < len(lines)-1 {
					end++ // trailing newline of this line
				}
				if end > size {
					end = size
				}
				st.commitEnd = end
			}
			if st.hasCommit {
				return st, nil
			}
		}
		if start == 0 {
			return st, nil
		}
		window *= 4
	}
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
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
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

	tail, terr := scanLogTail(evPath)
	if terr != nil {
		return nil, true, terr
	}
	events, dropped, rerr := readEvents(evPath, snapSeq)
	if rerr != nil {
		return nil, true, rerr
	}
	_ = dropped
	appliedEvents, maxEventSeq := filterCommittedEvents(events, tail.commitSeq, tail.hasCommit)
	applied := replayEvents(tree, appliedEvents)
	// Logs written before commit records existed may end with a torn batch. The
	// only reliable signal is a node event newer than every branch/head event;
	// a legitimate checkout/rollback writes head/branch events after its nodes,
	// so it must not be re-derived.
	if !tail.hasCommit && applied > 0 {
		if lastNode, lastHead := lastNodeAndHeadSeq(appliedEvents); lastNode > lastHead {
			deriveHeadsFromNodes(tree)
		}
	}
	if !restoredFromSnapshot && applied == 0 {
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
	if tail.hasCommit {
		if tail.commitSeq > lastSeq {
			lastSeq = tail.commitSeq
		}
	} else if maxEventSeq > lastSeq {
		lastSeq = maxEventSeq
	}
	traceFP := make(map[string]string, len(tree.Nodes))
	for id, n := range tree.Nodes {
		if fp := nodeTraceFingerprint(n); fp != "" {
			traceFP[id] = fp
		}
	}
	j := &logJournal{
		dir:           dir,
		seq:           lastSeq,
		snapshotAt:    snapSeq,
		initialized:   true,
		nodes:         make(map[string]bool, len(tree.Nodes)),
		traceFP:       traceFP,
		orderLen:      len(tree.Order),
		nodeCount:     len(tree.Nodes),
		branches:      make(map[string]string, len(tree.Branches)),
		head:          tree.HeadID,
		currentBranch: tree.CurrentBranch,
		title:         tree.Title,
		cwd:           tree.Cwd,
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
		case eventCwd:
			var p cwdEvent
			if json.Unmarshal(ev.Data, &p) != nil || p.Cwd == "" {
				continue
			}
			t.Cwd = p.Cwd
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
		case eventCommit:
			// Batch boundary: already filtered out by filterCommittedEvents.
			continue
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

// filterCommittedEvents keeps only the events covered by the last complete
// commit record. Logs written before commit records existed are applied in full
// and fixed up by deriveHeadsFromNodes.
func filterCommittedEvents(events []sessionEvent, committedSeq int64, hasCommit bool) (applied []sessionEvent, lastSeq int64) {
	for _, ev := range events {
		if ev.Seq > lastSeq {
			lastSeq = ev.Seq
		}
		if ev.Type == eventCommit {
			continue
		}
		if hasCommit && ev.Seq >= committedSeq {
			continue
		}
		applied = append(applied, ev)
	}
	return applied, lastSeq
}

// lastNodeAndHeadSeq returns the highest seq among node events and among
// branch/head events in the applied prefix.
func lastNodeAndHeadSeq(events []sessionEvent) (lastNode, lastHead int64) {
	for _, ev := range events {
		switch ev.Type {
		case eventNode:
			lastNode = ev.Seq
		case eventBranch, eventHead:
			if ev.Seq > lastHead {
				lastHead = ev.Seq
			}
		}
	}
	return lastNode, lastHead
}

// deriveHeadsFromNodes repairs branch heads and HEAD after replaying a
// pre-commit-record log whose last batch ended in a node event (the branch/head
// events never reached disk). A legitimate checkout/rollback is never re-derived
// because its head/branch events come after the node events.
func deriveHeadsFromNodes(t *Tree) {
	if len(t.Nodes) == 0 {
		return
	}
	if t.Branches == nil {
		t.Branches = map[string]string{}
	}
	newest := map[string]string{}
	for _, id := range t.Order {
		if n := t.Nodes[id]; n != nil {
			newest[n.Branch] = id
		}
	}
	for id, n := range t.Nodes {
		if n == nil {
			continue
		}
		if _, ok := newest[n.Branch]; !ok {
			newest[n.Branch] = id
		}
	}
	for branch, next := range newest {
		head, ok := t.Branches[branch]
		if !ok {
			t.Branches[branch] = next
			continue
		}
		if next != "" && (head == "" || t.Nodes[head] == nil || isStrictDescendant(t.Nodes, head, next)) {
			t.Branches[branch] = next
		}
	}
	if t.CurrentBranch == "" {
		t.CurrentBranch = "main"
	}
	cur := t.CurrentBranch
	head := t.HeadID
	if head == "" || t.Nodes[head] == nil {
		head = t.Branches[cur]
	}
	if next := newest[cur]; next != "" && next != head && (head == "" || isStrictDescendant(t.Nodes, head, next)) {
		head = next
	}
	if head != "" {
		t.HeadID = head
		t.Branches[cur] = head
	}
}

func isStrictDescendant(nodes map[string]*Node, ancestor, descendant string) bool {
	if ancestor == "" || descendant == "" || ancestor == descendant {
		return false
	}
	seen := map[string]bool{}
	for cur := descendant; cur != "" && !seen[cur]; {
		seen[cur] = true
		if cur == ancestor {
			return true
		}
		n := nodes[cur]
		if n == nil {
			return false
		}
		cur = n.ParentID
	}
	return false
}
