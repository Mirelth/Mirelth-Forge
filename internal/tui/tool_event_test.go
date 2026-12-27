package tui

import "testing"

func TestAppendToolCallEventKeepsParallelEntriesLive(t *testing.T) {
	m := NewModel(100, 30)
	m.AppendToolCallEvent("c1", "read_file", "a.go")
	m.AppendToolCallEvent("c2", "read_file", "b.go")
	m.AppendToolCallEvent("c3", "grep", "pattern")

	if len(m.Entries) != 3 {
		t.Fatalf("expected 3 tool entries, got %d", len(m.Entries))
	}
	for i, e := range m.Entries {
		if !e.Live || e.Incomplete {
			t.Fatalf("entry %d must stay live for a pre-emitted parallel batch: %+v", i, e)
		}
	}
	if m.Entries[0].Command != "a.go" || m.Entries[1].Command != "b.go" || m.Entries[2].Command != "pattern" {
		t.Fatalf("command previews lost: %+v", m.Entries)
	}

	// Results arrive in call order but must correlate by ToolCallID even when
	// delivered out of order.
	m.AppendToolResultEvent("c2", "body-b")
	if m.Entries[1].Live || m.Entries[1].Body != "body-b" {
		t.Fatalf("c2 result not applied by id: %+v", m.Entries[1])
	}
	if !m.Entries[0].Live || !m.Entries[2].Live {
		t.Fatalf("finishing c2 must leave peer entries live: %+v", m.Entries)
	}
	m.AppendToolResultEvent("c1", "body-a")
	m.AppendToolResultEvent("c3", "body-c")
	for i, want := range []string{"body-a", "body-b", "body-c"} {
		e := m.Entries[i]
		if e.Live || e.Incomplete || e.Body != want {
			t.Fatalf("entry %d = %+v, want completed body %q", i, e, want)
		}
	}
	if m.ActiveToolName != "" || m.ActiveToolDetail != "" {
		t.Fatalf("active tool must clear after all results: %q %q", m.ActiveToolName, m.ActiveToolDetail)
	}
}

func TestAppendToolResultEventWithoutIDFallsBackToCallOrder(t *testing.T) {
	m := NewModel(100, 30)
	m.AppendToolCallEvent("", "read_file", "")
	m.AppendToolCallEvent("", "read_file", "")
	m.AppendToolResultEvent("", "first")
	if m.Entries[0].Live || m.Entries[0].Body != "first" || !m.Entries[1].Live {
		t.Fatalf("first id-less result must finalize earliest entry: %+v", m.Entries)
	}
	m.AppendToolResultEvent("", "second")
	if m.Entries[1].Live || m.Entries[1].Body != "second" {
		t.Fatalf("second id-less result must finalize next entry: %+v", m.Entries)
	}
}
