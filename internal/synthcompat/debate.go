package synthcompat

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	defaultDebateMaxRounds = 3
	debateEventBufferSize  = 100
)

// Debater defines a participant in a multi-round debate.
type Debater interface {
	PresentArgument(ctx context.Context, topic string) (string, error)
	RespondToArgument(ctx context.Context, opponentArg string) (string, error)
	ID() string
	Name() string
}

// Argument records a single statement made during a debate round.
type Argument struct {
	ID          string    `json:"id"`
	DebaterID   string    `json:"debater_id"`
	DebaterName string    `json:"debater_name"`
	Content     string    `json:"content"`
	Round       int       `json:"round"`
	Type        string    `json:"type"`
	RespondsTo  string    `json:"responds_to"`
	Timestamp   time.Time `json:"timestamp"`
}

// DebateResult holds the collected arguments and synthesis of a debate.
type DebateResult struct {
	Topic     string        `json:"topic"`
	Arguments []Argument    `json:"arguments"`
	Consensus string        `json:"consensus"`
	Rounds    int           `json:"rounds"`
	Agreement float64       `json:"agreement"`
	StartTime time.Time     `json:"start_time"`
	EndTime   time.Time     `json:"end_time"`
	Duration  time.Duration `json:"duration"`
}

// DebateConfig configures debate rounds and overall timeout.
type DebateConfig struct {
	MaxRounds int           `json:"max_rounds"`
	Timeout   time.Duration `json:"timeout"`
}

// DebateEvent describes lifecycle progress events emitted by Debate.
type DebateEvent struct {
	Type      string    `json:"type"`
	Timestamp time.Time `json:"timestamp"`
	Data      any       `json:"data"`
}

// Debate coordinates multi-round argument collection and synthesis across debaters.
type Debate struct {
	config   DebateConfig
	debaters []Debater
	mu       sync.RWMutex
	eventCh  chan *DebateEvent
}

// NewDebate creates a new Debate instance with default limits applied.
func NewDebate(config DebateConfig) *Debate {
	if config.MaxRounds <= 0 {
		config.MaxRounds = defaultDebateMaxRounds
	}
	if config.Timeout <= 0 {
		config.Timeout = 30 * time.Minute
	}
	return &Debate{
		config:   config,
		debaters: make([]Debater, 0),
		eventCh:  make(chan *DebateEvent, debateEventBufferSize),
	}
}

// AddDebater registers a unique participant.
func (d *Debate) AddDebater(debater Debater) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if debater == nil {
		return fmt.Errorf("debater cannot be nil")
	}
	for _, existing := range d.debaters {
		if existing.ID() == debater.ID() {
			return fmt.Errorf("debater with ID '%s' already exists", debater.ID())
		}
	}
	d.debaters = append(d.debaters, debater)
	return nil
}

// Execute runs up to MaxRounds of initial arguments and peer responses.
func (d *Debate) Execute(ctx context.Context, topic string) (*DebateResult, error) {
	startTime := time.Now()
	d.mu.RLock()
	if len(d.debaters) == 0 {
		d.mu.RUnlock()
		return nil, fmt.Errorf("no debaters added")
	}
	debatersCopy := make([]Debater, len(d.debaters))
	copy(debatersCopy, d.debaters)
	d.mu.RUnlock()

	d.emitEvent("debate_started", map[string]any{
		"topic":    topic,
		"debaters": len(debatersCopy),
	})

	result := &DebateResult{
		Topic:     topic,
		Arguments: make([]Argument, 0),
		StartTime: startTime,
	}

	ctx, cancel := context.WithTimeout(ctx, d.config.Timeout)
	defer cancel()

	for round := 1; round <= d.config.MaxRounds; round++ {
		select {
		case <-ctx.Done():
			result.EndTime = time.Now()
			result.Duration = result.EndTime.Sub(startTime)
			result.Rounds = round - 1
			return result, ctx.Err()
		default:
		}
		if round == 1 {
			result.Arguments = append(result.Arguments, d.collectInitialArguments(ctx, topic, debatersCopy, round)...)
		} else {
			result.Arguments = append(result.Arguments, d.collectResponses(ctx, debatersCopy, result.Arguments, round)...)
		}
		d.emitEvent("round_completed", map[string]any{
			"round":      round,
			"total_args": len(result.Arguments),
		})
	}

	result.Consensus = d.synthesizeConsensus(result.Arguments)
	result.Rounds = d.config.MaxRounds
	result.Agreement = d.calculateAgreement(result.Arguments)
	result.EndTime = time.Now()
	result.Duration = result.EndTime.Sub(startTime)

	d.emitEvent("debate_completed", map[string]any{
		"rounds":    result.Rounds,
		"arguments": len(result.Arguments),
		"agreement": result.Agreement,
	})
	return result, nil
}

func (d *Debate) collectInitialArguments(ctx context.Context, topic string, debaters []Debater, round int) []Argument {
	var wg sync.WaitGroup
	argsCh := make(chan Argument, len(debaters))
	for _, debater := range debaters {
		wg.Add(1)
		go func(db Debater) {
			defer wg.Done()
			content, err := db.PresentArgument(ctx, topic)
			if err != nil {
				return
			}
			argsCh <- Argument{
				ID:          generateArgumentID(db.ID(), round, 1),
				DebaterID:   db.ID(),
				DebaterName: db.Name(),
				Content:     content,
				Round:       round,
				Type:        "initial",
				Timestamp:   time.Now(),
			}
		}(debater)
	}
	wg.Wait()
	close(argsCh)
	args := make([]Argument, 0, len(debaters))
	for arg := range argsCh {
		args = append(args, arg)
	}
	return args
}

func (d *Debate) collectResponses(ctx context.Context, debaters []Debater, previousArgs []Argument, round int) []Argument {
	totalTasks := 0
	for _, prevArg := range previousArgs {
		for _, debater := range debaters {
			if prevArg.DebaterID != debater.ID() {
				totalTasks++
			}
		}
	}
	var wg sync.WaitGroup
	argsCh := make(chan Argument, totalTasks)
	maxConcurrent := len(debaters)
	if maxConcurrent > 10 {
		maxConcurrent = 10
	}
	sem := make(chan struct{}, maxConcurrent)
	for _, debater := range debaters {
		for _, prevArg := range previousArgs {
			if prevArg.DebaterID == debater.ID() {
				continue
			}
			wg.Add(1)
			go func(db Debater, targetArg Argument) {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()
				content, err := db.RespondToArgument(ctx, targetArg.Content)
				if err != nil {
					return
				}
				argsCh <- Argument{
					ID:          generateArgumentID(db.ID(), round, 2),
					DebaterID:   db.ID(),
					DebaterName: db.Name(),
					Content:     content,
					Round:       round,
					Type:        "response",
					RespondsTo:  targetArg.ID,
					Timestamp:   time.Now(),
				}
			}(debater, prevArg)
		}
	}
	wg.Wait()
	close(argsCh)
	args := make([]Argument, 0, totalTasks)
	for arg := range argsCh {
		args = append(args, arg)
	}
	return args
}

func (d *Debate) synthesizeConsensus(args []Argument) string {
	if len(args) == 0 {
		return "未达成任何共识"
	}
	var sb strings.Builder
	sb.Grow(256)
	contents := make([]string, 0, len(args))
	for _, arg := range args {
		sb.WriteByte('[')
		sb.WriteString(arg.DebaterName)
		sb.WriteString("]: ")
		sb.WriteString(arg.Content)
		contents = append(contents, sb.String())
		sb.Reset()
	}
	var consensus strings.Builder
	consensus.Grow(128 + 64*len(args))
	consensus.WriteString("经过 ")
	consensus.WriteString(strconv.Itoa(d.config.MaxRounds))
	consensus.WriteString(" 轮辩论，共收集了 ")
	consensus.WriteString(strconv.Itoa(len(args)))
	consensus.WriteString(" 个论点。\n\n主要观点：\n")
	consensus.WriteString(strings.Join(contents, "\n\n"))
	return consensus.String()
}

func (d *Debate) calculateAgreement(args []Argument) float64 {
	if len(args) == 0 {
		return 0
	}
	debaterArgs := make(map[string]int)
	for _, arg := range args {
		debaterArgs[arg.DebaterID]++
	}
	d.mu.RLock()
	totalDebaters := len(d.debaters)
	d.mu.RUnlock()
	if totalDebaters == 0 {
		return 0
	}
	participationRate := float64(len(debaterArgs)) / float64(totalDebaters)
	if participationRate > 1 {
		participationRate = 1
	}
	argDensity := float64(len(args)) / float64(totalDebaters)
	densityScore := argDensity / 5.0
	if densityScore > 1 {
		densityScore = 1
	}
	agreement := participationRate*0.6 + densityScore*0.4
	if agreement < 0 {
		return 0
	}
	if agreement > 1 {
		return 1
	}
	return agreement
}

func (d *Debate) emitEvent(eventType string, data any) {
	select {
	case d.eventCh <- &DebateEvent{Type: eventType, Timestamp: time.Now(), Data: data}:
	default:
	}
}

// Events returns the buffered event stream for this debate.
func (d *Debate) Events() <-chan *DebateEvent {
	return d.eventCh
}

// GetDebaters returns a copy of registered debaters.
func (d *Debate) GetDebaters() []Debater {
	d.mu.RLock()
	defer d.mu.RUnlock()
	out := make([]Debater, len(d.debaters))
	copy(out, d.debaters)
	return out
}

func generateArgumentID(debaterID string, round, seq int) string {
	return "arg-" + debaterID + "-r" + strconv.Itoa(round) + "-" + strconv.Itoa(seq)
}
