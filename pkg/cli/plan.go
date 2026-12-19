package cli

import (
	"fmt"
	"strings"

	"github.com/gentoomaniac/harness/pkg/engine"
	"github.com/gentoomaniac/harness/pkg/expect"
	"github.com/gentoomaniac/harness/pkg/runsheet"
)

// dryRun prints what the sheet would do and runs nothing, not even creating a run folder. It
// exits 1 when a command of the sheet would be refused by the allowlist: such a run can only fail.
func (e Env) dryRun(opts engine.Options) (int, error) {
	eng, err := engine.New(opts)
	if err != nil {
		return 0, err
	}
	plan, err := eng.Plan()
	if err != nil {
		return 0, err
	}
	fmt.Fprintf(e.Stdout, "plan for %q: %d steps, workspace %s\n", opts.Sheet.Name, len(plan), opts.Config.Workspace.WorkDir())
	warnings := Warnings(opts.Config, opts.Sheet)
	exit := 0
	for i, action := range plan {
		step := action.Step
		fmt.Fprintf(e.Stdout, "\n%d. %s (%s)", i+1, action.StepID, action.Kind)
		if step.Title != "" {
			fmt.Fprintf(e.Stdout, ": %s", step.Title)
		}
		fmt.Fprintln(e.Stdout)
		for _, line := range action.Actions {
			fmt.Fprintf(e.Stdout, "     %s\n", line)
		}
		if expectation := describeExpect(step.Expect); expectation != "" {
			fmt.Fprintf(e.Stdout, "     expect: %s\n", expectation)
		}
		fmt.Fprintf(e.Stdout, "     limits: %s\n", describeLimits(step))
		if action.Refused != "" {
			warnings = append(warnings, fmt.Sprintf("step %s would be refused: %s", action.StepID, action.Refused))
			exit = 1
		}
	}
	if len(warnings) > 0 {
		fmt.Fprintln(e.Stdout)
	}
	for _, warning := range warnings {
		fmt.Fprintln(e.Stdout, "warning: "+warning)
	}
	return exit, nil
}

// describeLimits is the step's timeout, retries and what happens when it fails.
func describeLimits(step runsheet.Step) string {
	line := fmt.Sprintf("timeout %s, retries %d, on_fail %s", step.Timeout.Std(), step.Retries, step.OnFail)
	if step.Kind == runsheet.KindLongCommand {
		line += fmt.Sprintf(", poll %s, settle %s", step.Poll.Std(), step.Settle.Std())
	}
	return line
}

// describeExpect lists the checks of an expect; "" when it has none (the default exit code 0
// then still applies).
func describeExpect(want expect.Expect) string {
	var parts []string
	if want.ExitCode != nil {
		parts = append(parts, fmt.Sprintf("exit_code %d", *want.ExitCode))
	}
	if want.LastLine != "" {
		parts = append(parts, fmt.Sprintf("last_line %q", want.LastLine))
	}
	if want.OutputEmpty {
		parts = append(parts, "output_empty")
	}
	if len(want.Contains) > 0 {
		parts = append(parts, fmt.Sprintf("contains %q", []string(want.Contains)))
	}
	if len(want.NotContains) > 0 {
		parts = append(parts, fmt.Sprintf("not_contains %q", []string(want.NotContains)))
	}
	for _, file := range want.Files {
		parts = append(parts, "file "+file.Path)
	}
	return strings.Join(parts, ", ")
}
