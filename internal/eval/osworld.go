package eval

import (
	"bytes"
	"compress/gzip"
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/computeruse"
)

//go:embed p3_5_osworld_lite.json.gz
var p35OSWorldLiteGZ []byte

var (
	p35RawOnce sync.Once
	p35Raw     []byte
)

func p35OSWorldLiteJSONBytes() []byte {
	p35RawOnce.Do(func() {
		zr, err := gzip.NewReader(bytes.NewReader(p35OSWorldLiteGZ))
		if err != nil {
			return
		}
		p35Raw, _ = io.ReadAll(zr)
		_ = zr.Close()
	})
	return p35Raw
}

// P35OSWorldLiteDefinition is the reproducible OSWorld-lite subset definition
// used by the P3-5 Computer Use benchmark. The canonical copy checked into the
// docs tree is docs/eval-baselines/computer-use-osworld-lite.json; a test keeps
// both byte-identical.
type P35OSWorldLiteDefinition struct {
	Dataset      string          `json:"dataset"`
	Version      string          `json:"version"`
	Description  string          `json:"description"`
	Environment  string          `json:"environment"`
	Simulated    bool            `json:"simulated"`
	TaskCount    int             `json:"task_count"`
	SmokeTaskIDs []string        `json:"smoke_task_ids"`
	Scoring      P35ScoringSpec  `json:"scoring"`
	Tasks        []P35OWorldTask `json:"tasks"`
}

// P35ScoringSpec documents the metrics and their formulas.
type P35ScoringSpec struct {
	Metrics []string          `json:"metrics"`
	Formula map[string]string `json:"formula"`
}

// P35OWorldTask is one OSWorld-lite task definition.
type P35OWorldTask struct {
	ID            string         `json:"id"`
	Title         string         `json:"title"`
	Category      string         `json:"category"`
	App           string         `json:"app"`
	Smoke         bool           `json:"smoke"`
	Instruction   string         `json:"instruction"`
	Initial       map[string]any `json:"initial,omitempty"`
	Injection     string         `json:"injection,omitempty"`
	Criteria      []P35Criterion `json:"criteria"`
	Plan          []P35PlanStep  `json:"plan"`
	CompositePlan []P35PlanStep  `json:"composite_plan"`
}

// P35Criterion is one state assertion checked after a task plan finishes.
type P35Criterion struct {
	Key   string `json:"key"`
	Op    string `json:"op"`
	Value any    `json:"value"`
}

// P35PlanStep is one tool round in a scripted plan.
type P35PlanStep struct {
	Tool   string       `json:"tool"`
	Target string       `json:"target,omitempty"`
	Text   string       `json:"text,omitempty"`
	Key    string       `json:"key,omitempty"`
	Steps  []P35ActStep `json:"steps,omitempty"`
	Code   string       `json:"code,omitempty"`
}

// P35ActStep is one sub-action inside a composite computer_act round.
type P35ActStep struct {
	Action string `json:"action"`
	Target string `json:"target,omitempty"`
	Text   string `json:"text,omitempty"`
	Key    string `json:"key,omitempty"`
}

// P35TaskResult records per-task success, tool rounds, duration and cost.
type P35TaskResult struct {
	ID             string   `json:"id"`
	Title          string   `json:"title"`
	Category       string   `json:"category"`
	Smoke          bool     `json:"smoke"`
	Passed         bool     `json:"passed"`
	Rounds         int      `json:"rounds"`
	PlannedRounds  int      `json:"plannedRounds"`
	DurationMs     int64    `json:"durationMs"`
	CostUSD        float64  `json:"costUsd"`
	InputTokens    int      `json:"inputTokens"`
	OutputTokens   int      `json:"outputTokens"`
	FailedCriteria []string `json:"failedCriteria,omitempty"`
	Error          string   `json:"error,omitempty"`
}

// P35Report aggregates one OSWorld-lite plan mode (single-step or composite).
type P35Report struct {
	Mode             string          `json:"mode"`
	Simulated        bool            `json:"simulated"`
	Total            int             `json:"total"`
	Passed           int             `json:"passed"`
	SuccessRate      float64         `json:"successRate"`
	SmokeTotal       int             `json:"smokeTotal"`
	SmokePassed      int             `json:"smokePassed"`
	SmokeSuccessRate float64         `json:"smokeSuccessRate"`
	TotalRounds      int             `json:"totalRounds"`
	AvgRounds        float64         `json:"avgRounds"`
	TotalDurationMs  int64           `json:"totalDurationMs"`
	AvgDurationMs    float64         `json:"avgDurationMs"`
	TotalCostUSD     float64         `json:"totalCostUsd"`
	AvgCostUSD       float64         `json:"avgCostUsd"`
	InputTokens      int             `json:"inputTokens"`
	OutputTokens     int             `json:"outputTokens"`
	Results          []P35TaskResult `json:"results"`
}

// P35Bundle is the complete offline baseline output consumed by the Python
// runner (`scripts/p3_5_osworld_lite.py`) and the baseline report.
type P35Bundle struct {
	Dataset                    string     `json:"dataset"`
	Version                    string     `json:"version"`
	Offline                    bool       `json:"offline"`
	Simulated                  bool       `json:"simulated"`
	TaskCount                  int        `json:"taskCount"`
	SmokeTaskIDs               []string   `json:"smokeTaskIds"`
	Single                     *P35Report `json:"single"`
	Composite                  *P35Report `json:"composite"`
	CompositeRoundReductionPct float64    `json:"compositeRoundReductionPct"`
}

// P35OSWorldLiteDefinitionFromJSON parses a definition payload.
func P35OSWorldLiteDefinitionFromJSON(data []byte) (*P35OSWorldLiteDefinition, error) {
	var def P35OSWorldLiteDefinition
	if err := json.Unmarshal(data, &def); err != nil {
		return nil, fmt.Errorf("解析 OSWorld-lite 定义失败：%w", err)
	}
	if len(def.Tasks) == 0 {
		return nil, fmt.Errorf("OSWorld-lite 定义不包含任何任务")
	}
	return &def, nil
}

// LoadP35OSWorldLiteDefinition returns the embedded OSWorld-lite definition.
func LoadP35OSWorldLiteDefinition() (*P35OSWorldLiteDefinition, error) {
	return P35OSWorldLiteDefinitionFromJSON(p35OSWorldLiteJSONBytes())
}

// P35OSWorldLiteRawJSON returns the embedded definition bytes.
func P35OSWorldLiteRawJSON() []byte {
	return append([]byte(nil), p35OSWorldLiteJSONBytes()...)
}

// RunP35OSWorldLiteOffline runs the subset against the deterministic SimDesktop
// backend in "single" or "composite" plan mode. Offline runs make no model API
// calls, so cost is zero while the same report schema carries token/cost fields
// for live runs.
func RunP35OSWorldLiteOffline(ctx context.Context, planMode string) (*P35Report, error) {
	if planMode != "single" && planMode != "composite" {
		return nil, fmt.Errorf("未知 planMode %q（支持 single/composite）", planMode)
	}
	def, err := LoadP35OSWorldLiteDefinition()
	if err != nil {
		return nil, err
	}
	return RunP35OSWorldLiteWithDefinition(ctx, def, planMode)
}

// RunP35OSWorldLiteWithDefinition executes an arbitrary OSWorld-lite
// definition, which keeps the harness testable with temporary fixtures.
func RunP35OSWorldLiteWithDefinition(ctx context.Context, def *P35OSWorldLiteDefinition, planMode string) (*P35Report, error) {
	if planMode != "single" && planMode != "composite" {
		return nil, fmt.Errorf("未知 planMode %q（支持 single/composite）", planMode)
	}
	if def == nil || len(def.Tasks) == 0 {
		return nil, fmt.Errorf("缺少任务定义")
	}
	report := &P35Report{Mode: planMode, Simulated: true, Total: len(def.Tasks)}
	var totalDuration int64
	for _, task := range def.Tasks {
		res := runP35Task(ctx, task, planMode)
		report.Results = append(report.Results, res)
		if res.Passed {
			report.Passed++
		}
		if task.Smoke {
			report.SmokeTotal++
			if res.Passed {
				report.SmokePassed++
			}
		}
		report.TotalRounds += res.Rounds
		totalDuration += res.DurationMs
		report.TotalCostUSD += res.CostUSD
		report.InputTokens += res.InputTokens
		report.OutputTokens += res.OutputTokens
	}
	report.SuccessRate = p35Percent(report.Passed, report.Total)
	report.SmokeSuccessRate = p35Percent(report.SmokePassed, report.SmokeTotal)
	if report.Total > 0 {
		report.AvgRounds = p35Round2(float64(report.TotalRounds) / float64(report.Total))
		report.AvgDurationMs = p35Round2(float64(totalDuration) / float64(report.Total))
		report.AvgCostUSD = p35Round4(report.TotalCostUSD / float64(report.Total))
	}
	report.TotalDurationMs = totalDuration
	return report, nil
}

// RunP35OSWorldLiteBundle runs both plan modes and computes the round reduction
// achieved by computer_act / computer_program composite rounds.
func RunP35OSWorldLiteBundle(ctx context.Context) (*P35Bundle, error) {
	def, err := LoadP35OSWorldLiteDefinition()
	if err != nil {
		return nil, err
	}
	single, err := RunP35OSWorldLiteWithDefinition(ctx, def, "single")
	if err != nil {
		return nil, err
	}
	composite, err := RunP35OSWorldLiteWithDefinition(ctx, def, "composite")
	if err != nil {
		return nil, err
	}
	reduction := 0.0
	if single.TotalRounds > 0 {
		reduction = p35Round2(float64(single.TotalRounds-composite.TotalRounds) / float64(single.TotalRounds) * 100)
	}
	return &P35Bundle{
		Dataset:                    def.Dataset,
		Version:                    def.Version,
		Offline:                    true,
		Simulated:                  true,
		TaskCount:                  len(def.Tasks),
		SmokeTaskIDs:               append([]string(nil), def.SmokeTaskIDs...),
		Single:                     single,
		Composite:                  composite,
		CompositeRoundReductionPct: reduction,
	}, nil
}

func runP35Task(ctx context.Context, task P35OWorldTask, planMode string) (res P35TaskResult) {
	res = P35TaskResult{
		ID:       task.ID,
		Title:    task.Title,
		Category: task.Category,
		Smoke:    task.Smoke,
	}
	start := time.Now()
	defer func() {
		res.DurationMs = time.Since(start).Milliseconds()
		if res.DurationMs < 0 {
			res.DurationMs = 0
		}
	}()
	plan := task.Plan
	if planMode == "composite" {
		plan = task.CompositePlan
		if len(plan) == 0 {
			plan = task.Plan
		}
	}
	res.PlannedRounds = len(plan)

	tmp, err := os.MkdirTemp("", "forge-p35-*")
	if err != nil {
		res.Error = "创建模拟工作目录失败：" + err.Error()
		return
	}
	defer os.RemoveAll(tmp)

	sim := computeruse.NewSimDesktop()
	for key, value := range task.Initial {
		if err := sim.SetValue(task.App+"."+key, value); err != nil {
			res.Error = err.Error()
			return
		}
	}
	if task.Injection != "" {
		sim.SetInjection(task.Injection)
	}
	sess := computeruse.NewWithBackend(tmp, sim)
	defer sess.Close()
	if err := sess.FocusWindow(ctx, computeruse.SimWindowID(task.App)); err != nil {
		res.Error = "聚焦初始窗口失败：" + err.Error()
		return
	}

	runner := &p35PlanRunner{sess: sess}
	for _, step := range plan {
		res.Rounds++
		if err := runner.exec(ctx, step); err != nil {
			res.Error = fmt.Sprintf("第 %d 轮 %s 失败：%v", res.Rounds, step.Tool, err)
			return
		}
	}
	failed := p35CheckCriteria(sim, task.Criteria)
	res.FailedCriteria = failed
	res.Passed = len(failed) == 0
	return
}

type p35PlanRunner struct {
	sess     *computeruse.Session
	controls []computeruse.Control
}

func (r *p35PlanRunner) exec(ctx context.Context, step P35PlanStep) error {
	switch step.Tool {
	case "computer_screenshot":
		_, err := r.sess.Screenshot(ctx, nil)
		return err
	case "computer_ui_tree":
		controls, err := r.sess.UITree(ctx, 120)
		if err != nil {
			return err
		}
		r.controls = controls
		return nil
	case "computer_click":
		ctrl, err := r.resolveControl(step.Target)
		if err != nil {
			return err
		}
		return r.sess.Click(ctx, ctrl.X, ctrl.Y, "left", 1)
	case "computer_type":
		return r.sess.Type(ctx, step.Text)
	case "computer_key":
		return r.sess.Key(ctx, step.Key)
	case "computer_act":
		return r.execAct(ctx, step.Steps)
	case "computer_program":
		return r.execProgram(ctx, step.Code)
	default:
		return fmt.Errorf("不支持的计划工具 %q", step.Tool)
	}
}

func (r *p35PlanRunner) resolveControl(target string) (computeruse.Control, error) {
	if strings.TrimSpace(target) == "" {
		return computeruse.Control{}, fmt.Errorf("点击目标为空")
	}
	if len(r.controls) == 0 {
		return computeruse.Control{}, fmt.Errorf("尚未获取 UI 控件树，计划需先执行 computer_ui_tree")
	}
	for _, c := range r.controls {
		if c.Text == target {
			return c, nil
		}
	}
	for _, c := range r.controls {
		if strings.EqualFold(strings.TrimSpace(c.Text), strings.TrimSpace(target)) {
			return c, nil
		}
	}
	labels := make([]string, 0, len(r.controls))
	for _, c := range r.controls {
		if c.Text != "" {
			labels = append(labels, c.Text)
		}
	}
	return computeruse.Control{}, fmt.Errorf("控件树中未找到目标 %q（可用控件：%s）", target, strings.Join(labels, ", "))
}

func (r *p35PlanRunner) execAct(ctx context.Context, steps []P35ActStep) error {
	for i, st := range steps {
		switch st.Action {
		case "click":
			ctrl, err := r.resolveControl(st.Target)
			if err != nil {
				return fmt.Errorf("步骤 %d: %w", i, err)
			}
			if err := r.sess.Click(ctx, ctrl.X, ctrl.Y, "left", 1); err != nil {
				return err
			}
		case "type":
			if err := r.sess.Type(ctx, st.Text); err != nil {
				return err
			}
		case "key":
			if err := r.sess.Key(ctx, st.Key); err != nil {
				return err
			}
		case "screenshot":
			if _, err := r.sess.Screenshot(ctx, nil); err != nil {
				return err
			}
		case "ui_tree":
			controls, err := r.sess.UITree(ctx, 120)
			if err != nil {
				return err
			}
			r.controls = controls
		default:
			return fmt.Errorf("步骤 %d: 不支持的复合动作 %q", i, st.Action)
		}
	}
	// computer_act captures a final screenshot by default; mirror it so the
	// composite round exercises the same capture path as the real tool.
	_, err := r.sess.Screenshot(ctx, nil)
	return err
}

var p35PlaceholderRE = regexp.MustCompile(`\{\{xy:([^{}]+)\}\}`)

func (r *p35PlanRunner) execProgram(ctx context.Context, code string) error {
	var resolveErr error
	expanded := p35PlaceholderRE.ReplaceAllStringFunc(code, func(match string) string {
		if resolveErr != nil {
			return match
		}
		sub := p35PlaceholderRE.FindStringSubmatch(match)
		if len(sub) != 2 {
			return match
		}
		ctrl, err := r.resolveControl(sub[1])
		if err != nil {
			resolveErr = err
			return match
		}
		return fmt.Sprintf("%d,%d", ctrl.X, ctrl.Y)
	})
	if resolveErr != nil {
		return resolveErr
	}
	_, err := r.sess.RunProgram(ctx, expanded, computeruse.ProgramOptions{
		Timeout: 15 * time.Second,
		MaxOps:  200,
	})
	return err
}

func p35CheckCriteria(sim *computeruse.SimDesktop, criteria []P35Criterion) []string {
	var failed []string
	for _, c := range criteria {
		got := sim.Value(c.Key)
		if !p35EvalCriterion(got, c.Op, c.Value) {
			failed = append(failed, fmt.Sprintf("%s(op=%s, want=%v) got %v", c.Key, c.Op, c.Value, got))
		}
	}
	return failed
}

func p35EvalCriterion(got any, op string, want any) bool {
	switch op {
	case "eq":
		return p35Equal(got, want)
	case "ne":
		return !p35Equal(got, want)
	case "contains":
		return p35Contains(got, want)
	case "not_contains":
		return !p35Contains(got, want)
	case "gte", "lte", "gt", "lt":
		g, okG := p35Number(got)
		w, okW := p35Number(want)
		if !okG || !okW {
			return false
		}
		switch op {
		case "gte":
			return g >= w
		case "lte":
			return g <= w
		case "gt":
			return g > w
		default:
			return g < w
		}
	case "len_eq", "len_gte", "len_lte":
		n, ok := p35Len(got)
		w, okW := p35Number(want)
		if !ok || !okW {
			return false
		}
		switch op {
		case "len_eq":
			return float64(n) == w
		case "len_gte":
			return float64(n) >= w
		default:
			return float64(n) <= w
		}
	default:
		return false
	}
}

func p35Equal(got, want any) bool {
	if gb, ok := got.(bool); ok {
		wb, ok := want.(bool)
		return ok && gb == wb
	}
	if gs, ok := got.(string); ok {
		ws, ok := want.(string)
		return ok && gs == ws
	}
	if gf, ok := p35Number(got); ok {
		if wf, ok := p35Number(want); ok {
			return gf == wf
		}
		return false
	}
	gb, err1 := json.Marshal(got)
	wb, err2 := json.Marshal(want)
	return err1 == nil && err2 == nil && string(gb) == string(wb)
}

func p35Contains(got any, want any) bool {
	needle := fmt.Sprint(want)
	switch g := got.(type) {
	case string:
		return strings.Contains(g, needle)
	case []string:
		for _, item := range g {
			if item == needle {
				return true
			}
		}
	case []any:
		for _, item := range g {
			if fmt.Sprint(item) == needle {
				return true
			}
		}
	}
	return false
}

func p35Number(v any) (float64, bool) {
	switch n := v.(type) {
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case float64:
		return n, true
	case float32:
		return float64(n), true
	case json.Number:
		f, err := n.Float64()
		return f, err == nil
	}
	return 0, false
}

func p35Len(v any) (int, bool) {
	switch x := v.(type) {
	case string:
		return len([]rune(x)), true
	case []string:
		return len(x), true
	case []any:
		return len(x), true
	case map[string]string:
		return len(x), true
	default:
		return 0, false
	}
}

func p35Percent(part, total int) float64 {
	if total <= 0 {
		return 0
	}
	return p35Round2(float64(part) / float64(total) * 100)
}

func p35Round2(v float64) float64 { return math.Round(v*100) / 100 }

func p35Round4(v float64) float64 { return math.Round(v*10000) / 10000 }
