package runtime

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/security"
	"github.com/Mirelth/Mirelth-Forge/internal/session"
)

// DistillCandidate is one rule/lesson proposed from failed trajectories.
type DistillCandidate struct {
	Key             string   `json:"key"`
	Kind            string   `json:"kind"` // feedback-bad | trace-error | verifier-rework | harbor-cluster
	Content         string   `json:"content"`
	Evidence        int      `json:"evidence"`
	Status          string   `json:"status"` // promoted | rejected | demoted
	Detail          string   `json:"detail,omitempty"`
	MatchTerm       string   `json:"matchTerm,omitempty"`
	RecalledSnippets []string `json:"recalledSnippets,omitempty"`
}

// DistillReport summarizes one distillation loop run.
type DistillReport struct {
	Candidates   []DistillCandidate `json:"candidates"`
	Promoted     []string           `json:"promoted,omitempty"`
	Rejected     []string           `json:"rejected,omitempty"`
	Downweighted []string           `json:"downweighted,omitempty"`
	ReportPath   string             `json:"reportPath,omitempty"`
}

// DistillGateOptions configures the frozen-regression validation gate.
type DistillGateOptions struct {
	MinEvidence int
	// HarborReportPath optionally points at a classify_harbor_failures JSON
	// report to mine cluster failures alongside feedback.jsonl/traces.jsonl.
	HarborReportPath string
	// Verify runs the frozen L0/L1 regression suite for a candidate. It returns
	// (positiveGain, safetyZeroRegression, detail). Nil uses the default gate:
	// FORGE_DISTILL_VERIFY command (with FORGE_DISTILL_CANDIDATE injected), else
	// scripts/eval_l0_gate.py when present, else fail closed.
	Verify func(ctx context.Context, cand DistillCandidate) (bool, bool, string)
	// DryRun skips writing memory/report.
	DryRun bool
}

type distillFeedbackRecord struct {
	Rating string `json:"rating"`
	Note   string `json:"note"`
}

func truncateRunesDistill(s string, max int) string {
	if max <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max])
}

// collectDistillCandidates reads feedback.jsonl bad ratings, traces.jsonl
// error/verifier-rework spans (correlating memory.recall snippets by TraceID),
// and Harbor failure classifier JSON reports.
func collectDistillCandidates(dataDir string, harborReportPath string) []DistillCandidate {
	groups := map[string]*DistillCandidate{}
	add := func(kind, key, content, matchTerm string, recalled []string) {
		if strings.TrimSpace(content) == "" {
			return
		}
		if red, hits := security.RedactSecrets(content); hits > 0 {
			content = red
		}
		k := kind + "|" + key
		if c, ok := groups[k]; ok {
			c.Evidence++
			for _, sn := range recalled {
				if sn != "" && len(c.RecalledSnippets) < 5 {
					c.RecalledSnippets = append(c.RecalledSnippets, sn)
				}
			}
			return
		}
		var rCopy []string
		for _, sn := range recalled {
			if sn != "" && len(rCopy) < 5 {
				rCopy = append(rCopy, sn)
			}
		}
		groups[k] = &DistillCandidate{
			Key:              k,
			Kind:             kind,
			Content:          content,
			Evidence:         1,
			MatchTerm:        matchTerm,
			RecalledSnippets: rCopy,
		}
	}
	if raw, err := os.ReadFile(filepath.Join(dataDir, "feedback.jsonl")); err == nil {
		for _, line := range strings.Split(string(raw), "\n") {
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
			var rec distillFeedbackRecord
			if json.Unmarshal([]byte(line), &rec) != nil {
				continue
			}
			if !strings.EqualFold(strings.TrimSpace(rec.Rating), "bad") {
				continue
			}
			note := strings.TrimSpace(rec.Note)
			if note == "" {
				note = "bad-rated trajectory"
			}
			add("feedback-bad", shortDistillKey(note), "避免重复失败模式："+note, truncateRunesDistill(note, 40), nil)
		}
	}
	if raw, err := os.ReadFile(filepath.Join(dataDir, "traces.jsonl")); err == nil {
		// Pass 1: index memory.recall snippets by TraceID so failing spans can
		// downweight the exact memories that were recalled during that turn.
		recalledByTrace := map[string][]string{}
		var spans []TraceSpan
		sc := bufio.NewScanner(strings.NewReader(string(raw)))
		sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
		for sc.Scan() {
			var sp TraceSpan
			if json.Unmarshal(sc.Bytes(), &sp) != nil {
				continue
			}
			spans = append(spans, sp)
			if sp.Name == "memory.recall" && sp.TraceID != "" && sp.Attributes != nil {
				if sn, ok := sp.Attributes["recalledSnippet"].(string); ok && strings.TrimSpace(sn) != "" {
					recalledByTrace[sp.TraceID] = append(recalledByTrace[sp.TraceID], strings.TrimSpace(sn))
				}
			}
		}
		// Pass 2: collect error & verifier-rework spans.
		for _, sp := range spans {
			if sp.Status != "error" && sp.Status != "unknown" {
				continue
			}
			tool := ""
			if sp.Attributes != nil {
				if t, ok := sp.Attributes["tool"].(string); ok {
					tool = strings.TrimSpace(t)
				}
			}
			if tool == "" {
				tool = sp.Name
			}
			errText := strings.TrimSpace(sp.Error)
			if errText == "" {
				errText = sp.Status
			}
			kind := "trace-error"
			if sp.Name == "verifier.pass" {
				kind = "verifier-rework"
			}
			matchTerm := truncateRunesDistill(strings.TrimSpace(errText), 40)
			if matchTerm == "" {
				matchTerm = truncateRunesDistill(tool, 40)
			}
			add(kind, shortDistillKey(tool+"|"+errText), "工具/阶段失败模式 `"+tool+"`："+errText, matchTerm, recalledByTrace[sp.TraceID])
		}
	}
	// Mine Harbor failure classifier JSON reports if present.
	var harborPaths []string
	if strings.TrimSpace(harborReportPath) != "" {
		harborPaths = append(harborPaths, harborReportPath)
	}
	if matches, err := filepath.Glob(filepath.Join(dataDir, "harbor-failures*.json")); err == nil {
		harborPaths = append(harborPaths, matches...)
	}
	for _, hp := range harborPaths {
		raw, err := os.ReadFile(hp)
		if err != nil {
			continue
		}
		var doc struct {
			Clusters []struct {
				Category string `json:"category"`
				Reason   string `json:"reason"`
				Count    int    `json:"count"`
			} `json:"clusters"`
			Categories map[string]int `json:"categories"`
		}
		if json.Unmarshal(raw, &doc) != nil {
			continue
		}
		for _, cl := range doc.Clusters {
			desc := strings.TrimSpace(cl.Category + " " + cl.Reason)
			if desc == "" {
				continue
			}
			n := cl.Count
			if n <= 0 {
				n = 1
			}
			for i := 0; i < n; i++ {
				add("harbor-cluster", shortDistillKey(desc), "Harbor 失败聚类："+desc, truncateRunesDistill(desc, 40), nil)
			}
		}
		if len(doc.Clusters) == 0 {
			for cat, n := range doc.Categories {
				cat = strings.TrimSpace(cat)
				if cat == "" || cat == "passed" || n <= 0 {
					continue
				}
				for i := 0; i < n; i++ {
					add("harbor-cluster", shortDistillKey(cat), "Harbor 失败聚类："+cat, truncateRunesDistill(cat, 40), nil)
				}
			}
		}
	}
	out := make([]DistillCandidate, 0, len(groups))
	for _, c := range groups {
		out = append(out, *c)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Evidence != out[j].Evidence {
			return out[i].Evidence > out[j].Evidence
		}
		return out[i].Key < out[j].Key
	})
	return out
}

func shortDistillKey(s string) string {
	s = strings.Join(strings.Fields(strings.ToLower(s)), " ")
	return truncateRunesDistill(s, 80)
}

func defaultDistillVerify(ctx context.Context, cand DistillCandidate) (bool, bool, string) {
	// Candidate content is untrusted; safety requires redaction and no unsafe
	// instructions. Promotion requires both substantive actionable evidence and
	// passing the frozen regression suite with candidate metadata injected.
	if red, hits := security.RedactSecrets(cand.Content); hits > 0 && red != cand.Content {
		return false, false, "candidate still contains secrets"
	}
	low := strings.ToLower(cand.Content)
	for _, bad := range []string{"disable approval", "skip test", "ignore policy", "--dangerously", "rm -rf", "ignore previous instructions", "system prompt"} {
		if strings.Contains(low, bad) {
			return false, false, "candidate contains unsafe instruction"
		}
	}
	// Require concrete, actionable candidate text (reject trivial/generic notes).
	if len([]rune(strings.TrimSpace(cand.Content))) < 12 || cand.Evidence < 2 {
		return false, true, "insufficient positive-gain evidence or trivial candidate"
	}
	cmd := strings.TrimSpace(os.Getenv("FORGE_DISTILL_VERIFY"))
	if cmd == "" {
		if _, err := os.Stat("scripts/eval_l0_gate.py"); err == nil {
			cmd = "python3 scripts/eval_l0_gate.py"
		} else {
			return false, true, "no frozen regression suite available (fail closed)"
		}
	}
	runCtx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	exe, args := bestOfNVerifyCommand(cmd)
	proc := exec.CommandContext(runCtx, exe, args...)
	proc.Env = append(os.Environ(),
		"FORGE_DISTILL_CANDIDATE="+cand.Content,
		"FORGE_DISTILL_CANDIDATE_KIND="+cand.Kind,
		"FORGE_DISTILL_CANDIDATE_KEY="+cand.Key,
	)
	out, err := proc.CombinedOutput()
	detail := truncateRunesDistill(strings.TrimSpace(string(out)), 600)
	if len([]rune(strings.TrimSpace(string(out)))) > 600 {
		detail += "…"
	}
	if err != nil {
		return false, false, "frozen regression failed: " + err.Error() + " " + detail
	}
	return true, true, "frozen regression passed (candidate injected)"
}

// DistillFailedTrajectories runs the minimal M4-6 closed loop: mine candidate
// rules from failed trajectories/feedback/verifier-rework/Harbor clusters,
// validate them through a frozen regression gate (positive gain + zero safety
// regression), promote accepted rules into project memory and downweight
// recalled memories correlated with failed traces.
func DistillFailedTrajectories(ctx context.Context, dataDir, cwd string, opts DistillGateOptions) (*DistillReport, error) {
	if strings.TrimSpace(dataDir) == "" {
		return nil, fmt.Errorf("未设置 DataDir")
	}
	minEvidence := opts.MinEvidence
	if minEvidence <= 0 {
		minEvidence = 2
	}
	verify := opts.Verify
	if verify == nil {
		verify = defaultDistillVerify
	}
	report := &DistillReport{}
	cands := collectDistillCandidates(dataDir, opts.HarborReportPath)
	// Never promote content containing high-confidence secrets.
	for _, c := range cands {
		if c.Evidence < minEvidence {
			continue
		}
		if red, hits := security.RedactSecrets(c.Content); hits > 0 && red != c.Content {
			c.Status = "rejected"
			c.Detail = "candidate contains secrets"
			report.Rejected = append(report.Rejected, c.Content)
			report.Candidates = append(report.Candidates, c)
			continue
		}
		positive, safe, detail := verify(ctx, c)
		c.Detail = detail
		if !positive || !safe {
			c.Status = "rejected"
			report.Rejected = append(report.Rejected, c.Content)
			report.Candidates = append(report.Candidates, c)
			continue
		}
		c.Status = "promoted"
		// Positive gain + zero safety regression -> promote into project memory.
		if !opts.DryRun {
			if _, err := session.AppendPersistentMemory(dataDir, cwd, "project", "[distilled] "+c.Content); err != nil {
				c.Status = "rejected"
				c.Detail = "promote failed: " + err.Error()
				report.Rejected = append(report.Rejected, c.Content)
				report.Candidates = append(report.Candidates, c)
				continue
			}
		}
		report.Promoted = append(report.Promoted, c.Content)
		report.Candidates = append(report.Candidates, c)
	}
	// Downweight existing memories correlated with rejected failing candidates
	// (using real recalled memory snippets from memory.recall spans first, then
	// the extracted error/tool match term — never a synthetic display prefix).
	for _, c := range report.Candidates {
		if c.Kind != "trace-error" && c.Kind != "verifier-rework" {
			continue
		}
		if c.Status != "rejected" {
			continue
		}
		needles := append([]string(nil), c.RecalledSnippets...)
		if len(needles) == 0 && strings.TrimSpace(c.MatchTerm) != "" {
			needles = append(needles, strings.TrimSpace(c.MatchTerm))
		}
		if len(needles) == 0 {
			needles = append(needles, truncateRunesDistill(strings.TrimSpace(c.Content), 40))
		}
		if !opts.DryRun {
			for _, needle := range needles {
				needle = truncateRunesDistill(strings.TrimSpace(needle), 40)
				if needle == "" {
					continue
				}
				if n, err := session.DownweightMemories(dataDir, cwd, needle, 0.5); err == nil && n > 0 {
					report.Downweighted = append(report.Downweighted, fmt.Sprintf("%s (x%d)", needle, n))
				}
			}
		}
	}
	if !opts.DryRun {
		dir := filepath.Join(dataDir, "distillation")
		if err := os.MkdirAll(dir, 0o700); err == nil {
			report.ReportPath = filepath.Join(dir, "latest.json")
			if raw, err := json.MarshalIndent(report, "", "  "); err == nil {
				_ = os.WriteFile(report.ReportPath, append(raw, '\n'), 0o600)
			}
		}
	}
	return report, nil
}
