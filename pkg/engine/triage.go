package engine

import (
	"context"

	"github.com/gentoomaniac/local-harness/pkg/runsheet"
)

// Decision is a triage answer (design.md §5, Triage decisions).
type Decision string

// The decisions a Triager may give.
const (
	DecisionRetry    Decision = "retry"
	DecisionFix      Decision = "fix"
	DecisionEscalate Decision = "escalate"
	// DecisionDone is never believed: only `expect` decides success, so it counts as escalate.
	DecisionDone Decision = "done"
)

// TriageInput is what a Triager gets to see about a failed step; it is all the model gets.
type TriageInput struct {
	Step    runsheet.Step
	Attempt int
	Command string
	// Output is the step's output capped to the config's output limits (capout.Cap).
	Output   string
	LastLine string
	// Failures are the expect failures (or the failure's own reason text).
	Failures []string
	// Reason is the failure type, e.g. expect_failed.
	Reason string
}

// TriageDecision is a Triager's answer.
type TriageDecision struct {
	Decision Decision
	// FixID names an entry of the step's known_fixes when Decision is DecisionFix.
	FixID string
	Notes string
}

// Triager judges a failed step. The engine counts the calls against limits.triage; task 3
// provides the model-backed implementation.
type Triager interface {
	Triage(ctx context.Context, input TriageInput) (TriageDecision, error)
}
