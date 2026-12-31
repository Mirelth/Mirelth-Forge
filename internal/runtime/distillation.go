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
	Key      string `json:"key"`
	Kind     string `json:"kind"` // feedback-bad | trace-error | verifier-rework
	Content  string `json:"content"`
	Evidence int    `json:"evidence"`
	Status   string `json:"status"` // promoted | rejected | demoted
	Detail   string `json:"detail,omitempty"`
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
	// Verify runs the frozen L0/L1 regression suite for a candidate. It returns
	// (positiveGain, safetyZeroRegression, detail). Nil uses the default gate:
	// FORGE_DISTILL_VERIFY command, else scripts/eval_l0_gate.py when present,
	// else fail closed (no promotion without evidence).
	Verify func(ctx context.Context, cand DistillCandidate) (bool, bool, string)
	// DryRun skips writing memory/report.
	DryRun bool
}

type distillFeedbackRecord struct {
	Rating string `json:"rating"`
	Note   string `json:"note"`
}

// collectDistillCandidates reads feedback.jsonl bad ratings and traces.jsonl
// error spans, grouping by normalized key with evidence counts.
func collectDistillCandidates(dataDir string) []DistillCandidate {
	groups := map[string]*DistillCandidate{}
	add := func(kind, key, content string) {
		if strings.TrimSpace(content) == "" {
			return
		}
		if _, hits := security.RedactSecrets(content); hits > 0 {
			content, _ = security.RedactSecrets(content)
		}
		k := kind + "|" + key
		if c, ok := groups[k]; ok {
			c.Evidence++
			return
		}
		groups[k] = &DistillCandidate{Key: k, Kind: kind, Content: content, Evidence: 1}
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
			add("feedback-bad", shortDistillKey(note), "避免重复失败模式："+note)
		}
	}
	if raw, err := os.ReadFile(filepath.Join(dataDir, "traces.jsonl")); err == nil {
		sc := bufio.NewScanner(strings.NewReader(string(raw)))
		sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
		for sc.Scan() {
			var sp TraceSpan
			if json.Unmarshal(sc.Bytes(), &sp) != nil {
				continue
			}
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
			add("trace-error", shortDistillKey(tool+"|"+errText), "工具/阶段失败模式 `"+tool+"`："+errText)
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
	if len(s) > 80 {
		s = s[:80]
	}
	return s
}

func defaultDistillVerify(ctx context.Context, cand DistillCandidate) (bool, bool, string) {
	// Candidate content is untrusted; safety requires redaction and no unsafe
	// instructions. Promotion only happens when the frozen regression suite
	// gives positive gain with zero safety regression.
	if red, hits := security.RedactSecrets(cand.Content); hits > 0 && red != cand.Content {
		return false, false, "candidate still contains secrets"
	}
	low := strings.ToLower(cand.Content)
	for _, bad := range []string{"disable approval", "skip test", "ignore policy", "--dangerously", "rm -rf"} {
		if strings.Contains(low, bad) {
			return false, false, "candidate contains unsafe instruction"
		}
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
	out, err := exec.CommandContext(runCtx, exe, args...).CombinedOutput()
	detail := strings.TrimSpace(string(out))
	if len(detail) > 600 {
		detail = detail[:600] + "…"
	}
	if err != nil {
		return false, false, "frozen regression failed: " + err.Error() + " " + detail
	}
	return true, true, "frozen regression passed"
}

// DistillFailedTrajectories runs the minimal M4-6 closed loop: mine candidate
// rules from failed trajectories/feedback, validate them through a frozen
// regression gate (positive gain + zero safety regression), promote accepted
// rules into project memory and downweight memories matching failed patterns.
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
	cands := collectDistillCandidates(dataDir)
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
	// Downweight existing memories that match rejected/failed candidate keys so
	// repeatedly failing recalled memories lose influence over time.
	for _, c := range report.Candidates {
		if c.Kind != "trace-error" {
			continue
		}
		if c.Status == "rejected" {
			needle := strings.TrimSpace(c.Content)
			if len(needle) > 40 {
				needle = needle[:40]
			}
			if !opts.DryRun {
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
