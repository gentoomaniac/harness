package engine

import (
	"fmt"
	"strings"

	"github.com/gentoomaniac/harness/pkg/config"
	"github.com/gentoomaniac/harness/pkg/runsheet"
)

// PlannedAction is what a step would do, for `--dry-run`.
type PlannedAction struct {
	StepID string
	Kind   runsheet.Kind
	// Step is the step with its variables expanded: its expect, limits and the like.
	Step runsheet.Step
	// Actions are the commands, edits and commits of the step in order, with variables expanded.
	Actions []string
	// Refused is set when the policy would refuse one of the step's commands, with the reason.
	Refused string
}

// Plan lists what the sheet would do, without doing it. Values a step captures are not known
// before the run: they show as ${name}.
func (e *Engine) Plan() ([]PlannedAction, error) {
	captured := map[string]string{}
	var plan []PlannedAction
	for _, step := range e.opts.Sheet.Steps {
		resolved, err := step.Resolve(e.vars, e.quotedValues(captured))
		if err != nil {
			return nil, fmt.Errorf("step %s: %w", step.ID, err)
		}
		action := PlannedAction{StepID: step.ID, Kind: step.Kind, Step: resolved}
		switch step.Kind {
		case runsheet.KindCommand:
			action.Actions = []string{resolved.Command}
		case runsheet.KindLongCommand:
			action.Actions = []string{"status: " + resolved.Status, "start: " + resolved.Command}
		case runsheet.KindEdit:
			action.Actions = []string{fmt.Sprintf("edit %s: replace %q with %q", resolved.File, resolved.Old, resolved.New)}
			if resolved.Verify != nil {
				action.Actions = append(action.Actions, "verify: "+resolved.Verify.Command)
			}
		case runsheet.KindEditFromWords:
			action.Actions = []string{
				fmt.Sprintf("the model edits %s: %s", strings.Join(resolved.Files, ", "), resolved.Instruction),
			}
			if resolved.Verify != nil {
				action.Actions = append(action.Actions, "verify: "+resolved.Verify.Command)
			}
		case runsheet.KindJudge:
			action.Actions = []string{"packet: " + resolved.Packet.Command}
			if len(resolved.Checks) > 0 {
				action.Actions = append(action.Actions, fmt.Sprintf("check %d files of the packet", len(resolved.Checks)))
			}
			if e.opts.Config.Judge.Mode == config.JudgeModeCall {
				action.Actions = append(action.Actions, "judge: "+e.opts.Config.Judge.Command)
			} else {
				action.Actions = append(action.Actions, "wait for a verdict in the round folder (judge mode stop)")
			}
		case runsheet.KindApplyFixes:
			list := "the last judge verdict's fix list"
			if resolved.Fixes != "" {
				list = resolved.Fixes
			}
			action.Actions = []string{
				"apply " + list + " in a transaction: exact edits all or none, then edit_from_words steps",
			}
			if resolved.Verify != nil {
				action.Actions = append(action.Actions, "verify: "+resolved.Verify.Command)
			}
			action.Actions = append(action.Actions, "commit the files that changed")
			if resolved.CommitMessage != "" {
				action.Actions[len(action.Actions)-1] += fmt.Sprintf(" (message %q unless the list has one)", resolved.CommitMessage)
			}
		case runsheet.KindCommit:
			action.Actions = []string{
				"git add -- " + strings.Join(resolved.Files, " "),
				fmt.Sprintf("git commit -m %q -- %s", resolved.Message, strings.Join(resolved.Files, " ")),
			}
		}
		action.Refused = e.firstRefusal(resolved)
		plan = append(plan, action)
		for name := range step.Capture {
			captured[name] = "${" + name + "}"
		}
	}
	return plan, nil
}

// firstRefusal returns why the policy would refuse one of the step's commands, or "".
func (e *Engine) firstRefusal(step runsheet.Step) string {
	var commands []string
	switch step.Kind {
	case runsheet.KindCommand:
		commands = []string{step.Command}
	case runsheet.KindLongCommand:
		commands = []string{step.Status, step.Command}
	case runsheet.KindJudge:
		commands = []string{step.Packet.Command}
	case runsheet.KindEdit, runsheet.KindEditFromWords, runsheet.KindApplyFixes:
		if step.Verify != nil {
			commands = []string{step.Verify.Command}
		}
	}
	for _, command := range commands {
		if _, err := e.checkAllowed(command); err != nil {
			return fmt.Sprintf("%q: %v", command, err)
		}
	}
	return ""
}
