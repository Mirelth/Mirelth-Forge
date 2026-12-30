package session

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/security"
)

// ExportFormat is the serialization format accepted by /export.
type ExportFormat string

const (
	FormatMarkdown ExportFormat = "md"
	FormatJSON     ExportFormat = "json"
)

// ParseExportFormat normalizes a user-provided format name.
func ParseExportFormat(raw string) (ExportFormat, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "md", "markdown", "":
		return FormatMarkdown, true
	case "json":
		return FormatJSON, true
	}
	return "", false
}

type exportNode struct {
	ID        string   `json:"id"`
	Role      string   `json:"role"`
	Content   string   `json:"content"`
	Reasoning string   `json:"reasoning,omitempty"`
	Images    []string `json:"images,omitempty"`
	CreatedAt int64    `json:"createdAt"`
}

type exportDocument struct {
	ID            string         `json:"id"`
	Title         string         `json:"title"`
	Cwd           string         `json:"cwd"`
	Branch        string         `json:"branch"`
	CreatedAt     int64          `json:"createdAt"`
	UpdatedAt     int64          `json:"updatedAt"`
	UsageInput    int            `json:"usageInput,omitempty"`
	UsageOutput   int            `json:"usageOutput,omitempty"`
	CostUSD       float64        `json:"costUsd,omitempty"`
	RedactedCount int            `json:"redactedCount,omitempty"`
	Source        *SessionSource `json:"source,omitempty"`
	Nodes         []exportNode   `json:"nodes"`
}

// branchPath returns the nodes from root to the current branch head.
func branchPath(t *Tree) []*Node {
	if t == nil {
		return nil
	}
	head := t.HeadID
	if h, ok := t.Branches[t.CurrentBranch]; ok && h != "" {
		head = h
	}
	if head == "" && len(t.Nodes) == 1 {
		for id := range t.Nodes {
			head = id
		}
	}
	var rev []*Node
	seen := map[string]bool{}
	for id := head; id != "" && !seen[id]; {
		seen[id] = true
		n, ok := t.Nodes[id]
		if !ok {
			break
		}
		rev = append(rev, n)
		id = n.ParentID
	}
	out := make([]*Node, 0, len(rev))
	for i := len(rev) - 1; i >= 0; i-- {
		out = append(out, rev[i])
	}
	return out
}

func redactNode(n *Node) (exportNode, int) {
	content, c1 := security.RedactSecrets(n.Content)
	reasoning, c2 := security.RedactSecrets(n.Reasoning)
	return exportNode{
		ID:        n.ID,
		Role:      n.Role,
		Content:   content,
		Reasoning: reasoning,
		Images:    append([]string(nil), n.Images...),
		CreatedAt: n.CreatedAt,
	}, c1 + c2
}

// ExportJSON serializes the current branch as a redacted JSON document.
func ExportJSON(t *Tree) ([]byte, error) {
	title, c1 := security.RedactSecrets(t.Title)
	cwd, c2 := security.RedactSecrets(t.Cwd)
	doc := exportDocument{
		ID: t.ID, Title: title, Cwd: cwd, Branch: t.CurrentBranch,
		CreatedAt: t.CreatedAt, UpdatedAt: t.UpdatedAt,
		UsageInput: t.UsageInput, UsageOutput: t.UsageOutput, CostUSD: t.CostUSD,
		RedactedCount: c1 + c2,
	}
	if t.Source != nil {
		src := *t.Source
		doc.Source = &src
	}
	for _, n := range branchPath(t) {
		en, redacted := redactNode(n)
		doc.Nodes = append(doc.Nodes, en)
		doc.RedactedCount += redacted
	}
	return json.MarshalIndent(doc, "", "  ")
}

// ExportMarkdown renders the current branch as a readable transcript. Secrets
// are redacted before writing.
func ExportMarkdown(t *Tree) string {
	var sb strings.Builder
	redacted := 0
	rawTitle, tc := security.RedactSecrets(strings.TrimSpace(t.Title))
	redacted += tc
	title := strings.TrimSpace(rawTitle)
	if title == "" {
		title = "Forge session"
	}
	cwd, cc := security.RedactSecrets(t.Cwd)
	redacted += cc
	fmt.Fprintf(&sb, "# %s\n\n", title)
	fmt.Fprintf(&sb, "- Session: `%s`\n- Workspace: `%s`\n- Branch: `%s`\n", t.ID, cwd, t.CurrentBranch)
	fmt.Fprintf(&sb, "- Created: %s\n- Updated: %s\n", formatMillis(t.CreatedAt), formatMillis(t.UpdatedAt))
	if t.Source != nil && t.Source.Kind != "" {
		origin := t.Source.Kind
		if t.Source.OriginalID != "" {
			origin += " · " + t.Source.OriginalID
		}
		fmt.Fprintf(&sb, "- Imported from: %s\n", origin)
	}
	if t.UsageInput+t.UsageOutput > 0 || t.CostUSD > 0 {
		fmt.Fprintf(&sb, "- Tokens: in %d / out %d · Cost: $%.4f\n", t.UsageInput, t.UsageOutput, t.CostUSD)
	}
	sb.WriteString("\n---\n")
	for _, n := range branchPath(t) {
		en, count := redactNode(n)
		redacted += count
		label := strings.ToUpper(en.Role)
		if label == "" {
			label = "MESSAGE"
		}
		fmt.Fprintf(&sb, "\n## %s · %s\n\n", label, formatMillis(en.CreatedAt))
		if en.Reasoning != "" {
			fmt.Fprintf(&sb, "<details><summary>Reasoning</summary>\n\n%s\n\n</details>\n\n", en.Reasoning)
		}
		body := en.Content
		if len(en.Images) > 0 {
			body += fmt.Sprintf("\n\n_%d image(s) attached_", len(en.Images))
		}
		sb.WriteString(body)
		sb.WriteString("\n")
	}
	if redacted > 0 {
		fmt.Fprintf(&sb, "\n---\n\n_%d potential secret(s) were redacted while exporting._\n", redacted)
	}
	return strings.TrimRight(sb.String(), "\n") + "\n"
}

func formatMillis(ms int64) string {
	if ms <= 0 {
		return "-"
	}
	return time.UnixMilli(ms).UTC().Format("2006-01-02 15:04:05 UTC")
}
