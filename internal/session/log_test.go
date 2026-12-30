package session

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

type treeView struct {
	ID            string
	Title         string
	Cwd           string
	CurrentBranch string
	HeadID        string
	Branches      map[string]string
	Nodes         map[string]Node
	Order         []string
	State         *SessionState
	UsageInput    int
	UsageOutput   int
	CostUSD       float64
	CreatedAt     int64
	UpdatedAt     int64
	Source        *SessionSource
}

func viewOf(t *Tree) treeView {
	nodes := make(map[string]Node, len(t.Nodes))
	for id, n := range t.Nodes {
		nodes[id] = *n
	}
	return treeView{
		ID:            t.ID,
		Title:         t.Title,
		Cwd:           t.Cwd,
		CurrentBranch: t.CurrentBranch,
		HeadID:        t.HeadID,
		Branches:      t.Branches,
		Nodes:         nodes,
		Order:         t.Order,
		State:         t.State,
		UsageInput:    t.UsageInput,
		UsageOutput:   t.UsageOutput,
		CostUSD:       t.CostUSD,
		CreatedAt:     t.CreatedAt,
		UpdatedAt:     t.UpdatedAt,
		Source:        t.Source,
	}
}

func TestAppendOnlyLogRoundTrip(t *testing.T) {
	dir := t.TempDir()
	tree := NewTree(dir)
	n1 := tree.Append("user", "开始重构", "", 0)
	tree.Append("assistant", "先读代码", "", 1)
	if err := tree.Fork("experiment", n1.ID); err != nil {
		t.Fatal(err)
	}
	tree.Append("user", "另一条路径", "", 0)
	if err := tree.Checkout("main"); err != nil {
		t.Fatal(err)
	}
	tree.Append("assistant", "继续主线", "", 2)
	tree.RecordUsage(1234, 567, 0.0456)
	tree.SetState(SessionState{
		Mode:        "build",
		Todos:       []SavedTodo{{ID: "1", Content: "跑测试", Status: "pending"}},
		OutputFiles: map[string]string{"call-1": "/tmp/out.txt"},
		Tainted:     true,
		TaintSource: "web",
	})
	tree.Source = &SessionSource{Kind: "codex", OriginalID: "orig-1", ImportedAt: 42}

	if err := tree.Save(dir); err != nil {
		t.Fatalf("Save: %v", err)
	}
	if _, err := os.Stat(sessionEventsPath(dir, tree.ID)); err != nil {
		t.Fatalf("events.jsonl missing: %v", err)
	}
	if _, err := os.Stat(sessionSnapshotPath(dir, tree.ID)); err != nil {
		t.Fatalf("snapshot.json missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "sessions", tree.ID+".json")); !os.IsNotExist(err) {
		t.Fatalf("new sessions must not write the legacy json, got err=%v", err)
	}

	loaded, err := Load(dir, tree.ID)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got, want := viewOf(loaded), viewOf(tree); !reflect.DeepEqual(got, want) {
		t.Fatalf("round-trip mismatch:\n got %+v\nwant %+v", got, want)
	}
	if loaded.Branch() != "main" || loaded.NodeCount() != len(tree.Nodes) {
		t.Fatalf("unexpected loaded branch/nodes: %s/%d", loaded.Branch(), loaded.NodeCount())
	}

	// A second save with no mutations must not append records.
	evPath := sessionEventsPath(dir, tree.ID)
	before, _ := os.ReadFile(evPath)
	if err := loaded.Save(dir); err != nil {
		t.Fatalf("no-op Save: %v", err)
	}
	after, _ := os.ReadFile(evPath)
	if string(before) != string(after) {
		t.Fatalf("no-op Save appended %d bytes", len(after)-len(before))
	}
}

func TestAppendOnlyLogKeepsAppendsBounded(t *testing.T) {
	dir := t.TempDir()
	tree := NewTree(dir)
	for i := 0; i < 1200; i++ {
		tree.Append("user", fmt.Sprintf("node-%04d", i), "", 0)
	}
	if err := tree.Save(dir); err != nil {
		t.Fatalf("Save: %v", err)
	}
	evPath := sessionEventsPath(dir, tree.ID)
	snapPath := sessionSnapshotPath(dir, tree.ID)
	beforeInfo, err := os.Stat(evPath)
	if err != nil {
		t.Fatal(err)
	}
	snapBefore, err := os.Stat(snapPath)
	if err != nil {
		t.Fatal(err)
	}
	snapSeqBefore := readSnapshotSeq(snapPath)

	loaded, err := Load(dir, tree.ID)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if loaded.NodeCount() != 1200 {
		t.Fatalf("loaded %d nodes, want 1200", loaded.NodeCount())
	}
	loaded.Append("assistant", "delta-node", "", 0)
	if err := loaded.Save(dir); err != nil {
		t.Fatalf("delta Save: %v", err)
	}
	afterInfo, err := os.Stat(evPath)
	if err != nil {
		t.Fatal(err)
	}
	growth := afterInfo.Size() - beforeInfo.Size()
	if growth <= 0 {
		t.Fatalf("expected appended bytes, got %d", growth)
	}
	if growth > 2048 {
		t.Fatalf("appending one node to 1200 nodes wrote %d bytes; expected an O(1) delta", growth)
	}
	if growth*8 > snapBefore.Size() {
		t.Fatalf("delta append (%d bytes) is not small relative to the projection (%d bytes)", growth, snapBefore.Size())
	}
	if seq := readSnapshotSeq(snapPath); seq != snapSeqBefore {
		t.Fatalf("snapshot was rewritten for a small delta: seq %d -> %d", snapSeqBefore, seq)
	}
	reloaded, err := Load(dir, tree.ID)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.NodeCount() != 1201 {
		t.Fatalf("reloaded %d nodes, want 1201", reloaded.NodeCount())
	}
	if reloaded.HeadID != reloaded.Order[len(reloaded.Order)-1] {
		t.Fatalf("head %s is not the last ordered node", reloaded.HeadID)
	}
	if last := reloaded.Nodes[reloaded.HeadID]; last == nil || last.Content != "delta-node" {
		t.Fatalf("delta node content lost: %+v", last)
	}
	if reloaded.Nodes["n1"] == nil || reloaded.Nodes["n1"].Content != "node-0000" {
		t.Fatalf("early node content lost: %+v", reloaded.Nodes["n1"])
	}
}

func TestTornTrailingLineRecovery(t *testing.T) {
	dir := t.TempDir()
	tree := NewTree(dir)
	for i := 0; i < 5; i++ {
		tree.Append("user", fmt.Sprintf("消息 %d", i), "", 0)
	}
	if err := tree.Save(dir); err != nil {
		t.Fatal(err)
	}
	evPath := sessionEventsPath(dir, tree.ID)
	f, err := os.OpenFile(evPath, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(`{"seq":9999,"type":"node","data":{"id":"n9999","role":"user","content":"tor`); err != nil {
		t.Fatal(err)
	}
	f.Close()

	loaded, err := Load(dir, tree.ID)
	if err != nil {
		t.Fatalf("Load with torn tail: %v", err)
	}
	if loaded.NodeCount() != 5 {
		t.Fatalf("torn tail leaked a node: %d nodes", loaded.NodeCount())
	}
	if loaded.Nodes["n9999"] != nil {
		t.Fatal("torn record was applied")
	}

	loaded.Append("assistant", "crash-recovered", "", 0)
	if err := loaded.Save(dir); err != nil {
		t.Fatalf("Save after crash: %v", err)
	}
	raw, err := os.ReadFile(evPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"tor`) || strings.Contains(string(raw), "n9999") {
		t.Fatal("torn tail was not truncated before the next append")
	}
	reloaded, err := Load(dir, tree.ID)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.NodeCount() != 6 {
		t.Fatalf("post-crash append lost: %d nodes, want 6", reloaded.NodeCount())
	}
	found := false
	for _, n := range reloaded.Nodes {
		if n.Content == "crash-recovered" {
			found = true
		}
	}
	if !found {
		t.Fatal("post-crash message missing after reload")
	}
}

func TestLegacyJSONMigration(t *testing.T) {
	dir := t.TempDir()
	tree := NewTree(dir)
	tree.Title = "旧格式会话"
	tree.Append("user", "legacy-marker", "", 0)
	tree.Append("assistant", "旧回复", "", 0)
	tree.RecordUsage(10, 5, 0.01)
	tree.SetState(SessionState{Mode: "plan"})
	tree.Source = &SessionSource{Kind: "claude-code", OriginalID: "legacy-1"}

	legacyPath := filepath.Join(dir, "sessions", tree.ID+".json")
	if err := os.MkdirAll(filepath.Dir(legacyPath), 0o700); err != nil {
		t.Fatal(err)
	}
	legacyRaw, err := json.MarshalIndent(tree, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(legacyPath, legacyRaw, 0o600); err != nil {
		t.Fatal(err)
	}

	loaded, err := Load(dir, tree.ID)
	if err != nil {
		t.Fatalf("Load legacy: %v", err)
	}
	if got, want := viewOf(loaded), viewOf(tree); got.HeadID != want.HeadID || len(got.Nodes) != len(want.Nodes) {
		t.Fatalf("legacy load mismatch: got %d nodes (%s) want %d (%s)", len(got.Nodes), got.HeadID, len(want.Nodes), want.HeadID)
	}
	if loaded.Source == nil || loaded.Source.Kind != "claude-code" {
		t.Fatalf("legacy source marker lost: %+v", loaded.Source)
	}
	if in, out, cost := loaded.UsageTotals(); in != 10 || out != 5 || cost != 0.01 {
		t.Fatalf("legacy usage lost: %d/%d/%v", in, out, cost)
	}
	if st, ok := loaded.GetState(); !ok || st.Mode != "plan" {
		t.Fatalf("legacy state lost: %+v ok=%v", st, ok)
	}

	loaded.Append("user", "post-migration marker", "", 0)
	if err := loaded.Save(dir); err != nil {
		t.Fatalf("migrating Save: %v", err)
	}
	if _, err := os.Stat(sessionEventsPath(dir, tree.ID)); err != nil {
		t.Fatalf("events.jsonl not created on migration: %v", err)
	}
	if _, err := os.Stat(sessionSnapshotPath(dir, tree.ID)); err != nil {
		t.Fatalf("snapshot.json not created on migration: %v", err)
	}
	still, err := os.ReadFile(legacyPath)
	if err != nil {
		t.Fatalf("legacy json must stay readable: %v", err)
	}
	if string(still) != string(legacyRaw) {
		t.Fatal("legacy json was rewritten instead of left read-only")
	}

	// The new layout must win over the stale legacy file.
	reloaded, err := Load(dir, tree.ID)
	if err != nil {
		t.Fatal(err)
	}
	foundPost := false
	for _, n := range reloaded.Nodes {
		if n.Content == "post-migration marker" {
			foundPost = true
		}
	}
	if !foundPost {
		t.Fatalf("post-migration node missing, order=%v", reloaded.Order)
	}
	if reloaded.Source == nil || reloaded.Source.OriginalID != "legacy-1" {
		t.Fatalf("source marker lost during migration: %+v", reloaded.Source)
	}

	list, err := ListSessions(dir, dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 {
		t.Fatalf("legacy+log duplication: %d sessions, want 1 (%+v)", len(list), list)
	}
	hits, err := SearchSessions(dir, dir, "post-migration", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 1 || hits[0].ID != tree.ID {
		t.Fatalf("search over migrated session failed: %+v", hits)
	}
}

func TestSnapshotProjectionPeriodic(t *testing.T) {
	prev := snapshotEventInterval
	snapshotEventInterval = 3
	defer func() { snapshotEventInterval = prev }()

	dir := t.TempDir()
	tree := NewTree(dir)
	tree.Append("user", "一", "", 0)
	if err := tree.Save(dir); err != nil {
		t.Fatal(err)
	}
	snapPath := sessionSnapshotPath(dir, tree.ID)
	seq := readSnapshotSeq(snapPath)
	if seq == 0 {
		t.Fatal("expected an initial snapshot sequence")
	}
	for i := 0; i < 5; i++ {
		tree.Append("assistant", fmt.Sprintf("回答 %d", i), "", 0)
		if err := tree.Save(dir); err != nil {
			t.Fatal(err)
		}
	}
	newSeq := readSnapshotSeq(snapPath)
	if newSeq <= seq {
		t.Fatalf("snapshot sequence did not advance: %d -> %d", seq, newSeq)
	}
	loaded, err := Load(dir, tree.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.NodeCount() != 6 {
		t.Fatalf("nodes after periodic snapshots = %d, want 6", loaded.NodeCount())
	}

	// Garbage in the middle of the log is skipped without losing valid records.
	evPath := sessionEventsPath(dir, tree.ID)
	f, err := os.OpenFile(evPath, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString("not-json\n")
	f.Close()
	tree.Append("user", "after-garbage", "", 0)
	if err := tree.Save(dir); err != nil {
		t.Fatal(err)
	}
	loaded, err = Load(dir, tree.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.NodeCount() != 7 {
		t.Fatalf("nodes after garbage line = %d, want 7", loaded.NodeCount())
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func appendRawLine(t *testing.T, path string, line []byte) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.Write(append(line, '\n')); err != nil {
		t.Fatal(err)
	}
}

func treeContains(t *Tree, content string) bool {
	for _, n := range t.Nodes {
		if n.Content == content {
			return true
		}
	}
	return false
}

// A crash that persisted only the node event of a Save batch (before its
// branch/head events and commit record) must not apply that partial batch: the
// last committed HEAD, branches, order and active path stay intact.
func TestBatchPrefixCrashKeepsCommittedState(t *testing.T) {
	dir := t.TempDir()
	tree := NewTree(dir)
	n1 := tree.Append("user", "已确认第一条", "", 0)
	n2 := tree.Append("assistant", "已确认第二条", "", 0)
	if err := tree.Save(dir); err != nil {
		t.Fatalf("Save: %v", err)
	}
	if tree.HeadID != n2.ID {
		t.Fatalf("test setup head = %s, want %s", tree.HeadID, n2.ID)
	}

	// Simulate the crash: only the node event of the next batch reached disk.
	orphan := &Node{
		ID:        "n999",
		ParentID:  n2.ID,
		Branch:    "main",
		Role:      "user",
		Content:   "未提交的半批消息",
		CreatedAt: time.Now().UnixMilli(),
	}
	appendRawLine(t, sessionEventsPath(dir, tree.ID), mustJSON(t, sessionEvent{
		Seq: 999, Type: eventNode, Data: mustJSON(t, orphan),
	}))

	loaded, err := Load(dir, tree.ID)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if loaded.NodeCount() != 2 {
		t.Fatalf("partial batch leaked into the tree: %d nodes", loaded.NodeCount())
	}
	if _, ok := loaded.Nodes[orphan.ID]; ok {
		t.Fatal("uncommitted node was applied")
	}
	if loaded.HeadID != n2.ID {
		t.Fatalf("head = %s, want committed head %s", loaded.HeadID, n2.ID)
	}
	if loaded.Branches["main"] != n2.ID {
		t.Fatalf("branch head = %s, want %s", loaded.Branches["main"], n2.ID)
	}
	if len(loaded.Order) != 2 || loaded.Order[0] != n1.ID || loaded.Order[1] != n2.ID {
		t.Fatalf("order = %v, want [%s %s]", loaded.Order, n1.ID, n2.ID)
	}
	path := loaded.ActivePath()
	if len(path) != 2 || path[0].Content != "已确认第一条" || path[1].Content != "已确认第二条" {
		t.Fatalf("active path lost committed messages: %+v", path)
	}

	// The next save must drop the uncommitted suffix and start from the commit.
	loaded.Append("user", "恢复后的消息", "", 0)
	if err := loaded.Save(dir); err != nil {
		t.Fatalf("Save after crash: %v", err)
	}
	reloaded, err := Load(dir, tree.ID)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.NodeCount() != 3 || treeContains(reloaded, "未提交的半批消息") {
		t.Fatalf("crash recovery wrong: nodes=%d containsOrphan=%v", reloaded.NodeCount(), treeContains(reloaded, "未提交的半批消息"))
	}
	if !treeContains(reloaded, "恢复后的消息") {
		t.Fatal("post-crash message missing")
	}
	raw, err := os.ReadFile(sessionEventsPath(dir, tree.ID))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "未提交的半批消息") {
		t.Fatal("uncommitted batch prefix was not truncated")
	}
}

// Logs written before commit records existed can end with a partial batch. They
// are applied in full and the head/branch pointers are re-derived from the node
// events so the newest message stays on the active path.
func TestCommitlessLogDerivesHeadsFromNodes(t *testing.T) {
	dir := t.TempDir()
	tree := NewTree(dir)
	n1 := tree.Append("user", "旧日志第一条", "", 0)
	n2 := tree.Append("assistant", "旧日志第二条", "", 0)
	if err := tree.Save(dir); err != nil {
		t.Fatalf("Save: %v", err)
	}
	evPath := sessionEventsPath(dir, tree.ID)

	// Strip commit records to produce a pre-commit-record log.
	raw, err := os.ReadFile(evPath)
	if err != nil {
		t.Fatal(err)
	}
	var kept [][]byte
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.TrimSpace(line) == "" || strings.Contains(line, `"type":"commit"`) {
			continue
		}
		kept = append(kept, []byte(line))
	}
	if err := os.WriteFile(evPath, append(bytesJoinLines(kept), '\n'), 0o600); err != nil {
		t.Fatal(err)
	}

	// Crash after appending only the node for the third message.
	orphan := &Node{
		ID:        "n3",
		ParentID:  n2.ID,
		Branch:    "main",
		Role:      "user",
		Content:   "旧日志未完成的第三条",
		CreatedAt: time.Now().UnixMilli(),
	}
	appendRawLine(t, evPath, mustJSON(t, sessionEvent{
		Seq: 9999, Type: eventNode, Data: mustJSON(t, orphan),
	}))

	loaded, err := Load(dir, tree.ID)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if loaded.HeadID != orphan.ID {
		t.Fatalf("derived head = %s, want %s", loaded.HeadID, orphan.ID)
	}
	if loaded.Branches["main"] != orphan.ID {
		t.Fatalf("derived branch head = %s, want %s", loaded.Branches["main"], orphan.ID)
	}
	if len(loaded.Order) != 3 || loaded.Order[2] != orphan.ID {
		t.Fatalf("order = %v, want three nodes in append order", loaded.Order)
	}
	path := loaded.ActivePath()
	if len(path) != 3 || path[2].Content != "旧日志未完成的第三条" {
		t.Fatalf("active path lost the newest message: %+v", path)
	}
	if loaded.Nodes[n1.ID] == nil {
		t.Fatal("earliest node lost during derivation")
	}
}

func bytesJoinLines(lines [][]byte) []byte {
	var out []byte
	for i, line := range lines {
		if i > 0 {
			out = append(out, '\n')
		}
		out = append(out, line...)
	}
	return out
}

// Two handles loaded from the same session must not silently overwrite each
// other: the stale handle's Save is rejected, and after reloading both messages
// are persisted.
func TestConcurrentHandlesRejectStaleSave(t *testing.T) {
	dir := t.TempDir()
	seed := NewTree(dir)
	seed.Append("user", "seed", "", 0)
	if err := seed.Save(dir); err != nil {
		t.Fatalf("seed Save: %v", err)
	}

	a, err := Load(dir, seed.ID)
	if err != nil {
		t.Fatal(err)
	}
	b, err := Load(dir, seed.ID)
	if err != nil {
		t.Fatal(err)
	}

	a.Append("assistant", "from-a", "", 0)
	if err := a.Save(dir); err != nil {
		t.Fatalf("first handle Save: %v", err)
	}

	b.Append("assistant", "from-b stale", "", 0)
	err = b.Save(dir)
	if !errors.Is(err, ErrSessionChanged) {
		t.Fatalf("stale handle Save err = %v, want ErrSessionChanged", err)
	}

	mid, err := Load(dir, seed.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !treeContains(mid, "from-a") {
		t.Fatal("confirmed message from the first handle was lost")
	}
	if treeContains(mid, "from-b stale") {
		t.Fatal("stale handle silently overwrote the session")
	}

	// Reloading the stale handle lets it append without losing either message.
	b2, err := Load(dir, seed.ID)
	if err != nil {
		t.Fatal(err)
	}
	b2.Append("assistant", "from-b", "", 0)
	if err := b2.Save(dir); err != nil {
		t.Fatalf("reloaded handle Save: %v", err)
	}
	final, err := Load(dir, seed.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !treeContains(final, "from-a") || !treeContains(final, "from-b") {
		t.Fatalf("messages lost after reload: %v", final.Order)
	}
	if path := final.ActivePath(); len(path) != 3 {
		t.Fatalf("active path = %d messages, want 3", len(path))
	}
	if final.HeadID == "" || final.Branches["main"] != final.HeadID {
		t.Fatalf("head/branch inconsistent: head=%s branch=%s", final.HeadID, final.Branches["main"])
	}
}

// The fixture mirrors a log produced by the pre-commit-record writer (016af28):
// three appended nodes followed by a legitimate checkout back to n1. Load must
// keep the rollback; deriving from the newest node would undo it.
func TestCommitlessRollbackFixturePreservesCheckout(t *testing.T) {
	fixture, err := os.ReadFile(filepath.Join("testdata", "commitless-rollback", "events.jsonl"))
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	dataDir := t.TempDir()
	id := "rollback-sess"
	dir := sessionDir(dataDir, id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sessionEventsPath(dataDir, id), fixture, 0o600); err != nil {
		t.Fatal(err)
	}

	loaded, err := Load(dataDir, id)
	if err != nil {
		t.Fatalf("Load fixture: %v", err)
	}
	if loaded.HeadID != "n1" {
		t.Fatalf("rollback head = %s, want n1 (newest node n3 must not win)", loaded.HeadID)
	}
	if loaded.Branches["main"] != "n1" {
		t.Fatalf("rollback branch head = %s, want n1", loaded.Branches["main"])
	}
	if loaded.NodeCount() != 3 {
		t.Fatalf("nodes = %d, want 3", loaded.NodeCount())
	}
	if len(loaded.Order) != 3 || loaded.Order[0] != "n1" || loaded.Order[2] != "n3" {
		t.Fatalf("order = %v, want [n1 n2 n3]", loaded.Order)
	}
	path := loaded.ActivePath()
	if len(path) != 1 || path[0].Content != "root message" {
		t.Fatalf("active path after rollback = %+v, want only the root message", path)
	}

	// Continuing from the rollback keeps history and moves the head forward.
	loaded.Append("user", "after rollback", "", 0)
	if err := loaded.Save(dataDir); err != nil {
		t.Fatalf("Save after rollback: %v", err)
	}
	reloaded, err := Load(dataDir, id)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.HeadID != "n4" || reloaded.Branches["main"] != "n4" {
		t.Fatalf("head after append = %s/%s, want n4", reloaded.HeadID, reloaded.Branches["main"])
	}
	if reloaded.Nodes["n3"] == nil || !treeContains(reloaded, "third message") {
		t.Fatal("rolled-back history was lost")
	}
	if got := reloaded.ActivePath(); len(got) != 2 || got[1].Content != "after rollback" {
		t.Fatalf("active path after append = %+v", got)
	}
}

func writeLegacySessionFile(t *testing.T, dataDir string, tree *Tree) {
	t.Helper()
	raw, err := json.MarshalIndent(tree, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dataDir, "sessions", tree.ID+".json")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

// A handle loaded from legacy <id>.json must not overwrite a v2 log created by
// another process between its Load and its first Save.
func TestLegacyHandleRejectedAfterConcurrentMigration(t *testing.T) {
	dataDir := t.TempDir()
	legacy := NewTree(dataDir)
	legacy.Append("user", "legacy one", "", 0)
	legacy.Append("assistant", "legacy two", "", 0)
	writeLegacySessionFile(t, dataDir, legacy)

	stale, err := Load(dataDir, legacy.ID)
	if err != nil {
		t.Fatalf("Load legacy: %v", err)
	}
	migrator, err := Load(dataDir, legacy.ID)
	if err != nil {
		t.Fatal(err)
	}
	migrator.Append("user", "from-migrator", "", 0)
	if err := migrator.Save(dataDir); err != nil {
		t.Fatalf("migrator Save: %v", err)
	}

	stale.Append("user", "from-stale-legacy", "", 0)
	err = stale.Save(dataDir)
	if !errors.Is(err, ErrSessionChanged) {
		t.Fatalf("legacy handle Save err = %v, want ErrSessionChanged", err)
	}

	disk, err := Load(dataDir, legacy.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !treeContains(disk, "from-migrator") {
		t.Fatal("migrator's node was overwritten")
	}
	if treeContains(disk, "from-stale-legacy") {
		t.Fatal("stale legacy handle overwrote the migrated log")
	}
	if disk.NodeCount() != 3 {
		t.Fatalf("nodes after rejected migration = %d, want 3", disk.NodeCount())
	}
}

// The node-id guard refuses to persist a node whose id is already committed.
func TestNodeConflictRejected(t *testing.T) {
	dir := t.TempDir()
	tree := NewTree(dir)
	tree.Append("user", "one", "", 0)
	tree.Append("assistant", "two", "", 0)
	if err := tree.Save(dir); err != nil {
		t.Fatal(err)
	}
	evPath := sessionEventsPath(dir, tree.ID)
	before, err := os.Stat(evPath)
	if err != nil {
		t.Fatal(err)
	}

	loaded, err := Load(dir, tree.ID)
	if err != nil {
		t.Fatal(err)
	}
	dupID := loaded.Order[0]
	dup := *loaded.Nodes[dupID]
	dup.Content = "conflicting duplicate"
	loaded.Nodes[dupID] = &dup
	loaded.Order = append(loaded.Order, dupID)

	err = loaded.Save(dir)
	if !errors.Is(err, ErrNodeConflict) {
		t.Fatalf("Save err = %v, want ErrNodeConflict", err)
	}
	after, err := os.Stat(evPath)
	if err != nil {
		t.Fatal(err)
	}
	if after.Size() != before.Size() {
		t.Fatalf("conflicting Save wrote %d bytes", after.Size()-before.Size())
	}
	reloaded, err := Load(dir, tree.ID)
	if err != nil {
		t.Fatal(err)
	}
	if treeContains(reloaded, "conflicting duplicate") {
		t.Fatal("conflicting node reached the log")
	}
	if reloaded.NodeCount() != 2 {
		t.Fatalf("nodes = %d, want 2", reloaded.NodeCount())
	}
}

func TestPlanLogEventsPreservesCursorOnNilOrderEntry(t *testing.T) {
	dir := t.TempDir()
	tree := NewTree(dir)
	n1 := tree.Append("user", "first", "", 0)
	if err := tree.Save(dir); err != nil {
		t.Fatal(err)
	}
	tree.Order = append(tree.Order, "missing-node")
	events, plan := tree.planLogEvents(tree.journal, time.Now().UnixMilli())
	if len(events) != 0 {
		t.Fatalf("expected 0 events for nil order entry, got %d", len(events))
	}
	if plan.orderLen != 1 {
		t.Fatalf("expected plan.orderLen=1 to preserve cursor before missing-node, got %d (n1=%s)", plan.orderLen, n1.ID)
	}
}

func TestConcurrentSessionSavesSerializeWithFileLock(t *testing.T) {
	dir := t.TempDir()
	tree := NewTree(dir)
	tree.Append("user", "init", "", 0)
	if err := tree.Save(dir); err != nil {
		t.Fatal(err)
	}
	h1, err := Load(dir, tree.ID)
	if err != nil {
		t.Fatal(err)
	}
	h2, err := Load(dir, tree.ID)
	if err != nil {
		t.Fatal(err)
	}
	h1.Append("assistant", "from-h1", "", 0)
	h2.Append("assistant", "from-h2", "", 0)

	start := make(chan struct{})
	errs := make(chan error, 2)
	var wg sync.WaitGroup
	for _, h := range []*Tree{h1, h2} {
		wg.Add(1)
		go func(tr *Tree) {
			defer wg.Done()
			<-start
			errs <- tr.Save(dir)
		}(h)
	}
	close(start)
	wg.Wait()
	close(errs)

	var okCount, changedCount int
	for e := range errs {
		if e == nil {
			okCount++
		} else if errors.Is(e, ErrSessionChanged) {
			changedCount++
		} else {
			t.Fatalf("unexpected Save error: %v", e)
		}
	}
	if okCount != 1 || changedCount != 1 {
		t.Fatalf("expected 1 success and 1 ErrSessionChanged, got ok=%d changed=%d", okCount, changedCount)
	}
	reloaded, err := Load(dir, tree.ID)
	if err != nil {
		t.Fatalf("Load after concurrent Save: %v", err)
	}
	if reloaded.NodeCount() != 2 {
		t.Fatalf("nodes = %d, want 2", reloaded.NodeCount())
	}
}

func TestH17FirstSaveTruncatesDirtyHead(t *testing.T) {
	dir := t.TempDir()
	tree := NewTree(dir)
	tree.Cwd = dir
	evPath := sessionEventsPath(dir, tree.ID)
	if err := os.MkdirAll(filepath.Dir(evPath), 0o700); err != nil {
		t.Fatal(err)
	}
	// Simulate a crashed writer leaving an uncommitted garbage prefix before
	// the very first commit (commitEnd == 0).
	if err := os.WriteFile(evPath, []byte("{\"seq\":1,\"type\":\"node\",\"data\":{\"id\":\"ghost\"}}\nnot-json\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	tree.Append("user", "hello", "", 0)
	if err := tree.Save(dir); err != nil {
		t.Fatalf("Save: %v", err)
	}
	raw, err := os.ReadFile(evPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "ghost") || strings.Contains(string(raw), "not-json") {
		t.Fatalf("dirty uncommitted head was not truncated:\n%s", raw)
	}
	loaded, err := Load(dir, tree.ID)
	if err != nil {
		t.Fatalf("LoadTree: %v", err)
	}
	if len(loaded.Nodes) != 1 {
		t.Fatalf("loaded %d nodes, want 1", len(loaded.Nodes))
	}
}

func TestH18NodeToolTracePersistedAndUpdated(t *testing.T) {
	dir := t.TempDir()
	tree := NewTree(dir)
	tree.Append("user", "run tests", "", 0)
	n := tree.Append("assistant", "checking", "think", 0)
	n.ToolCalls = []ToolCall{{ID: "call-1", Name: "bash", Arguments: `{"command":"go test ./..."}`, StartedAt: 100}}
	if err := tree.Save(dir); err != nil {
		t.Fatalf("first Save: %v", err)
	}
	// Attach the result after the node was already persisted: Save must emit an
	// updated node event rather than dropping the trace.
	n.ToolResults = []ToolResult{{
		CallID: "call-1", Name: "bash", Content: "ok", OutputRef: "out-123",
		Truncated: true, DurationMs: 42,
	}}
	n.Usage = &NodeUsage{InputTokens: 120, OutputTokens: 30, CacheReadTokens: 80, CostUSD: 0.001}
	n.Model = "claude-sonnet-4-5"
	n.ModelParams = map[string]any{"temperature": 0.2}
	if err := tree.Save(dir); err != nil {
		t.Fatalf("second Save: %v", err)
	}
	raw, err := os.ReadFile(sessionEventsPath(dir, tree.ID))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"toolCalls"`, `"toolResults"`, `"outputRef":"out-123"`, `"truncated":true`, `"durationMs":42`, `"inputTokens":120`, `"modelParams"`} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("events.jsonl missing %s:\n%s", want, raw)
		}
	}
	loaded, err := Load(dir, tree.ID)
	if err != nil {
		t.Fatal(err)
	}
	got := loaded.Nodes[n.ID]
	if got == nil || len(got.ToolCalls) != 1 || len(got.ToolResults) != 1 {
		t.Fatalf("reloaded trace missing: %+v", got)
	}
	if got.ToolResults[0].OutputRef != "out-123" || !got.ToolResults[0].Truncated || got.ToolResults[0].DurationMs != 42 {
		t.Fatalf("reloaded tool result mismatch: %+v", got.ToolResults[0])
	}
	if got.Usage == nil || got.Usage.CacheReadTokens != 80 || got.Model != "claude-sonnet-4-5" {
		t.Fatalf("reloaded usage/model mismatch: %+v", got)
	}
}
