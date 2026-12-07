package session

import (
	"strings"
	"testing"
)

func TestNonlinearSessionTreeAndSnapshotRollback(t *testing.T) {
	dir := t.TempDir()
	tree := NewTree(dir)

	n1 := tree.Append("user", "初始化项目", "", 0)
	n2 := tree.Append("assistant", "已写入 main.go", "", 1)
	n3 := tree.Append("user", "再加一个配置", "", 0)
	_ = tree.Append("assistant", "修改失败了", "", 2)

	if len(tree.ActivePath()) != 4 {
		t.Fatalf("expected 4 nodes on active path, got %d", len(tree.ActivePath()))
	}

	// Fork from n2 to try an alternative path
	if err := tree.Fork("exp", n2.ID); err != nil {
		t.Fatalf("Fork failed: %v", err)
	}
	tree.Append("user", "走另一条方案", "", 0)
	path := tree.ActivePath()
	if len(path) != 3 || path[0].ID != n1.ID || path[2].Content != "走另一条方案" {
		t.Fatalf("unexpected forked path: %+v", path)
	}

	// Checkout back to main and rollback to snapshot #2 (rewinds to n3)
	if err := tree.Checkout("main"); err != nil {
		t.Fatal(err)
	}
	newHead, err := tree.RollbackToSnapshot(2)
	if err != nil {
		t.Fatalf("RollbackToSnapshot: %v", err)
	}
	if newHead != n3.ID {
		t.Fatalf("expected rollback head %s, got %s", n3.ID, newHead)
	}
	if tree.Branches["undo-2"] == "" {
		t.Fatal("expected abandoned path preserved in undo-2 branch")
	}

	rendered := tree.RenderTree()
	if !strings.Contains(rendered, "<- HEAD") || !strings.Contains(rendered, "exp") {
		t.Fatalf("unexpected tree render:\n%s", rendered)
	}

	if err := tree.Save(dir); err != nil {
		t.Fatalf("Save: %v", err)
	}
	loaded, err := Load(dir, tree.ID)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if loaded.HeadID != tree.HeadID {
		t.Fatalf("loaded head mismatch: %s != %s", loaded.HeadID, tree.HeadID)
	}
	if _, err := Load(dir, "../evil"); err == nil {
		t.Fatal("expected path traversal session id to be rejected")
	}
}

func TestSessionCompactionUsageAndListing(t *testing.T) {
	dir := t.TempDir()
	tree := NewTree(dir)
	tree.Append("user", strings.Repeat("早期需求分析 ", 60), "", 0)
	tree.Append("assistant", strings.Repeat("早期方案说明 ", 60), "", 0)
	tree.Append("user", "最近一轮问题", "", 0)
	tree.Append("assistant", "最近一轮回答", "", 0)

	before := tree.EstimatedContextTokens()
	sumNode, compacted := tree.Compact("精简技术摘要：已完成初始化", 2)
	if sumNode == nil || compacted != 2 {
		t.Fatalf("expected 2 compacted nodes, got node=%v compacted=%d", sumNode, compacted)
	}
	ctxPath := tree.ActiveContextPath()
	if len(ctxPath) != 3 || ctxPath[0].Role != "summary" || ctxPath[2].Content != "最近一轮回答" {
		t.Fatalf("unexpected ActiveContextPath after Compact: %+v", ctxPath)
	}
	if after := tree.EstimatedContextTokens(); after >= before {
		t.Fatalf("expected compacted token estimate (%d) < before (%d)", after, before)
	}

	tree.RecordUsage(1200, 450, 0.0125)
	if tree.UsageInput != 1200 || tree.UsageOutput != 450 || tree.CostUSD != 0.0125 {
		t.Fatalf("unexpected usage recorded: %+v", tree)
	}
	if err := tree.Save(dir); err != nil {
		t.Fatalf("Save: %v", err)
	}
	list, err := ListSessions(dir, dir, 10)
	if err != nil || len(list) != 1 || list[0].ID != tree.ID {
		t.Fatalf("ListSessions failed: list=%+v err=%v", list, err)
	}
	latest, err := LatestSession(dir, dir)
	if err != nil || latest.ID != tree.ID {
		t.Fatalf("LatestSession failed: latest=%+v err=%v", latest, err)
	}

	if _, err := AppendPersistentMemory(dir, dir, "global", "prefer concise Chinese replies"); err != nil {
		t.Fatal(err)
	}
	if _, err := AppendPersistentMemory(dir, dir, "project", "run go test ./... before commit"); err != nil {
		t.Fatal(err)
	}
	mem := LoadPersistentMemory(dir, dir, 4000)
	if !strings.Contains(mem, "prefer concise Chinese replies") || !strings.Contains(mem, "run go test ./... before commit") {
		t.Fatalf("unexpected persistent memory content:\n%s", mem)
	}
	if err := ClearPersistentMemory(dir, dir, "project"); err != nil {
		t.Fatal(err)
	}
	mem2 := LoadPersistentMemory(dir, dir, 4000)
	if strings.Contains(mem2, "run go test") || !strings.Contains(mem2, "prefer concise") {
		t.Fatalf("expected only project memory cleared, got:\n%s", mem2)
	}
}
