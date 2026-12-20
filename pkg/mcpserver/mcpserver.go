// Package mcpserver is `harness mcp`: the harness as an MCP server, so a coordinator (Claude
// Code, say) can start runs, follow them and hand in judge verdicts (R16, design.md §8).
//
// Everything a client sends is untrusted. Each argument is validated before it is used, sizes
// are capped, a path must lie inside the workspace and pass the same guard the engine uses, and
// nothing goes through a shell. A tool that cannot do what was asked answers with an error that
// says what to do instead.
package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/gentoomaniac/harness/pkg/capout"
	"github.com/gentoomaniac/harness/pkg/cli"
	"github.com/gentoomaniac/harness/pkg/config"
	"github.com/gentoomaniac/harness/pkg/engine"
	"github.com/gentoomaniac/harness/pkg/pathguard"
	"github.com/gentoomaniac/harness/pkg/report"
	"github.com/gentoomaniac/harness/pkg/rundir"
)

// Caps on what a client may send, and on what a tool answers with.
const (
	maxPathBytes   = 4096
	maxVars        = 32
	maxVarBytes    = 4096
	maxSheetBytes  = 1 << 20
	defaultRuns    = 20
	maxRuns        = 100
	maxReportBytes = 16 << 10
	maxReasonBytes = 4 << 10
	// maxJournalTail is how much of the end of events.jsonl status and report read, whatever the journal's size.
	maxJournalTail = 256 << 10
)

// Server is the harness's MCP tools over one workspace.
type Server struct {
	env cli.Env
}

// New makes the MCP server of the workspace env describes: its config is found like for any
// command (`harness.toml` in the current directory or the --workspace folder, or next to a
// sheet). The config is resolved once, here, and every tool uses that file: a sheet's own
// adjacent harness.toml must not replace the config the sheet was checked against. A run or
// resume starts a detached process of env.Executable, or of this binary. A config that is not
// found or does not load is an error here: serving on and looking again at each call could pick
// up a config that appeared later, or an adjacent one the allowlist was never meant for.
func New(env cli.Env) (*mcp.Server, error) {
	path, err := env.FindConfig()
	if err != nil {
		return nil, err
	}
	env.Config = path
	if _, err := env.LoadConfig(path); err != nil {
		return nil, err
	}
	s := &Server{env: env}
	server := mcp.NewServer(&mcp.Implementation{Name: "harness", Version: env.Version}, &mcp.ServerOptions{
		Instructions: "Drive harness runs: run starts a run sheet in the background and returns its id; " +
			"status and report show where it stands; list_runs lists runs; resume continues a run that stopped, " +
			"escalated or was interrupted; submit_verdict hands in the verdict a run waits for in judge mode stop.",
	})
	mcp.AddTool(server, &mcp.Tool{Name: "run", Description: "Start a run sheet in the background and return the run id at once. The config is the workspace's harness.toml, never an argument; the sheet must match a glob of its [mcp] sheets list (else the call is refused and the owner has to add it), and vars may only set names the sheet declares in its vars. Follow the run with status."}, s.run)
	mcp.AddTool(server, &mcp.Tool{Name: "status", Description: "Where a run stands: status, current step, job, counters, last incident, judge wait. Defaults to the latest run."}, s.status)
	mcp.AddTool(server, &mcp.Tool{Name: "list_runs", Description: "The runs of the workspace, newest first."}, s.listRuns)
	mcp.AddTool(server, &mcp.Tool{Name: "resume", Description: "Continue a stopped, escalated or interrupted run in the background. Refused for a finished run, a changed sheet or config, or a run another process drives. Waits about a second for the background process to start; confirm that it runs with status."}, s.resume)
	mcp.AddTool(server, &mcp.Tool{Name: "report", Description: "The report of a run, built from its state and events: steps with outcome and attempts, failures caught per type, tokens, model time against job time, judge rounds, unattended or not, and a summary block. Capped; the complete report.md is in the run folder. Defaults to the latest run."}, s.report)
	mcp.AddTool(server, &mcp.Tool{Name: "submit_verdict", Description: "Hand in the verdict for the judge round a run waits for (judge mode stop) and continue the run in the background; waits about a second for the background process to start, then confirm with status. Read the round's request.md (status shows judge_wait, with the round number) first. fixes, only with CHANGES REQUIRED, is the text of a fixes.json, for example: {\"steps\": [{\"id\": \"title\", \"kind\": \"edit\", \"file\": \"page.txt\", \"old\": \"draft\", \"new\": \"final\"}]}"}, s.submitVerdict)
	return server, nil
}

// Serve is `harness mcp`: it serves the tools to the MCP client on this process's standard
// input and output until the client hangs up or ctx ends. Standard output belongs to the
// protocol, so what the harness would print there goes to standard error.
func Serve(ctx context.Context, env cli.Env) error {
	env.Stdout = os.Stderr
	server, err := New(env)
	if err != nil {
		return fmt.Errorf("harness mcp cannot start: %w", err)
	}
	return server.Run(ctx, &mcp.StdioTransport{})
}

// RunArgs are the arguments of the run tool.
type RunArgs struct {
	Sheet string            `json:"sheet" jsonschema:"path of the run sheet, inside the workspace (relative to its working directory, or absolute)"`
	Vars  map[string]string `json:"vars,omitempty" jsonschema:"variables of the sheet, name to value"`
}

// Started is what run and resume answer with.
type Started struct {
	RunID string `json:"run_id,omitempty"`
	// Folder is the run folder.
	Folder string `json:"folder,omitempty"`
	// Log is the output of the background process.
	Log  string `json:"log"`
	Next string `json:"next"`
}

func (s *Server) run(_ context.Context, _ *mcp.CallToolRequest, args RunArgs) (*mcp.CallToolResult, Started, error) {
	cfg, err := s.env.LoadConfig("")
	if err != nil {
		return nil, Started{}, err
	}
	sheet, err := checkSheet(cfg, args.Sheet)
	if err != nil {
		return nil, Started{}, err
	}
	vars, err := checkVars(args.Vars)
	if err != nil {
		return nil, Started{}, err
	}
	id, logPath, err := s.env.Launch(cli.RunArgs{Sheet: sheet, CallerVars: vars})
	if err != nil {
		return nil, Started{}, err
	}
	run, err := s.env.OpenRun(id)
	if err != nil {
		return nil, Started{}, err
	}
	return nil, Started{RunID: id, Folder: run.Dir, Log: logPath, Next: "follow it with the status tool, run_id " + id}, nil
}

// checkSheet returns the absolute path of the sheet. The sheet must be one the owner lists in
// [mcp] sheets, a regular file of a sane size inside the workspace, outside its deny list, with
// no symlink on the way, and not a file the harness or a judge writes: the run folder, the
// verdict folder. Without that list a caller could run any file of the workspace as a sheet,
// among them what a coordinator or a fix list wrote.
func checkSheet(cfg *config.Config, sheet string) (string, error) {
	if len(cfg.MCP.Sheets) == 0 {
		return "", errors.New("run is refused: no sheets may be started over MCP; the owner lists them in harness.toml under [mcp] sheets (globs relative to the workspace)")
	}
	if sheet == "" || len(sheet) > maxPathBytes || strings.ContainsRune(sheet, 0) {
		return "", fmt.Errorf("sheet: give the path of a run sheet (at most %d bytes)", maxPathBytes)
	}
	root := cfg.Workspace.Root
	guard, err := pathguard.New(root, cfg.Workspace.Deny)
	if err != nil {
		return "", err
	}
	defer guard.Close()
	rel, err := guard.RelNoSymlinks(cfg.Workspace.WorkDir(), sheet)
	if err != nil {
		return "", fmt.Errorf("sheet %q is refused: %w; use a sheet inside the workspace %s", sheet, err, root)
	}
	if !slices.ContainsFunc(cfg.MCP.Sheets, func(pattern string) bool { ok, _ := path.Match(pattern, filepath.ToSlash(rel)); return ok }) {
		return "", fmt.Errorf("sheet %q is not in [mcp] sheets of harness.toml; the owner adds it there", sheet)
	}
	full, err := guard.ResolveFrom(cfg.Workspace.WorkDir(), sheet)
	if err != nil {
		return "", err
	}
	// Both sides are compared with their symlinks resolved: a verdict folder that is a link
	// to another folder of the workspace must exclude the sheets of the folder it points to.
	for _, folder := range []string{rundir.HarnessFolder(root), verdictFolder(cfg)} {
		if folder == "" {
			continue
		}
		real, err := guard.Resolve(folder)
		if err != nil {
			continue // outside the workspace or denied: no sheet is there
		}
		if inside, err := filepath.Rel(real, full); err == nil && filepath.IsLocal(inside) {
			return "", fmt.Errorf("sheet %q lies in %s, where the harness and judges write; it cannot be started over MCP", sheet, folder)
		}
	}
	info, err := os.Lstat(full)
	switch {
	case err != nil:
		return "", fmt.Errorf("sheet %q: %w", sheet, err)
	case !info.Mode().IsRegular():
		return "", fmt.Errorf("sheet %q is not a regular file", sheet)
	case info.Size() > maxSheetBytes:
		return "", fmt.Errorf("sheet %q is %d bytes, over the limit of %d", sheet, info.Size(), maxSheetBytes)
	}
	return full, nil
}

// verdictFolder is the part of judge.verdict_dir that does not depend on the round or the
// run, as an absolute path; empty when the template starts with a placeholder.
func verdictFolder(cfg *config.Config) string {
	static, _, _ := strings.Cut(cfg.Judge.VerdictDir, "{")
	static = static[:strings.LastIndex(static, "/")+1]
	if static == "" {
		return ""
	}
	if filepath.IsAbs(static) {
		return filepath.Clean(static)
	}
	return filepath.Join(cfg.Workspace.WorkDir(), static)
}

// checkVars turns the variables into --caller-var values. Here only the sizes and the count;
// that a name is declared by the sheet and what a value may contain is checked where the
// variables are used (cli.ParseCallerVars), which every route to a run goes through.
func checkVars(vars map[string]string) ([]string, error) {
	if len(vars) > maxVars {
		return nil, fmt.Errorf("vars: at most %d variables, got %d", maxVars, len(vars))
	}
	pairs := make([]string, 0, len(vars))
	for name, value := range vars {
		if len(name) > maxVarBytes || len(value) > maxVarBytes || strings.ContainsRune(name+value, 0) || strings.Contains(name, "=") {
			return nil, fmt.Errorf("vars: variable %q is too long (at most %d bytes), has a NUL byte, or has = in its name", capout.OneLine(name, 40), maxVarBytes)
		}
		pairs = append(pairs, name+"="+value)
	}
	return pairs, nil
}

// RunIDArgs name a run; an empty id means the latest run.
type RunIDArgs struct {
	RunID string `json:"run_id,omitempty" jsonschema:"run id as list_runs shows it; default: the latest run"`
}

func (s *Server) status(_ context.Context, _ *mcp.CallToolRequest, args RunIDArgs) (*mcp.CallToolResult, cli.StatusView, error) {
	run, err := s.env.OpenRun(args.RunID)
	if err != nil {
		return nil, cli.StatusView{}, err
	}
	events, err := readEventsTail(run)
	if err != nil {
		return nil, cli.StatusView{}, err
	}
	view, err := cli.BuildStatusFrom(run, time.Now(), events)
	return nil, view, err
}

// readEventsTail reads the end of the run's journal, whatever its size; a run that has no
// journal yet has no events.
func readEventsTail(run *rundir.Run) ([]map[string]any, error) {
	events, err := run.ReadEventsTail(maxJournalTail)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	return events, nil
}

// ListArgs are the arguments of list_runs.
type ListArgs struct {
	Limit int `json:"limit,omitempty" jsonschema:"how many runs to list, newest first (0 = default 20, at most 100)"`
}

// RunRow is one run of list_runs.
type RunRow struct {
	RunID  string `json:"run_id"`
	Status string `json:"status"`
	// Driven is whether a harness process drives the run now.
	Driven         bool    `json:"driven"`
	Sheet          string  `json:"sheet,omitempty"`
	StartedAt      string  `json:"started_at,omitempty"`
	ElapsedSeconds float64 `json:"elapsed_seconds,omitempty"`
	// Problem says why the run could not be read.
	Problem string `json:"problem,omitempty"`
}

// RunList is the answer of list_runs.
type RunList struct {
	Runs []RunRow `json:"runs"`
}

func (s *Server) listRuns(_ context.Context, _ *mcp.CallToolRequest, args ListArgs) (*mcp.CallToolResult, RunList, error) {
	limit := args.Limit
	switch {
	case limit < 0 || limit > maxRuns:
		return nil, RunList{}, fmt.Errorf("limit: between 1 and %d, or 0 for the default %d", maxRuns, defaultRuns)
	case limit == 0:
		limit = defaultRuns
	}
	cfg, err := s.env.LoadConfig("")
	if err != nil {
		return nil, RunList{}, err
	}
	ids, err := rundir.List(cfg.Workspace.Root)
	if err != nil {
		return nil, RunList{}, err
	}
	list := RunList{Runs: []RunRow{}}
	for i := len(ids) - 1; i >= 0 && len(list.Runs) < limit; i-- {
		row := RunRow{RunID: ids[i]}
		run, err := rundir.Open(cfg.Workspace.Root, cfg.Workspace.Deny, ids[i])
		if err == nil {
			var view cli.StatusView
			// From the state alone: a journal of a run can be any size, a listing reads many.
			if view, err = cli.BuildStatusFrom(run, time.Now(), nil); err == nil {
				row.Status, row.Driven, row.Sheet, row.ElapsedSeconds = view.Status, view.Driven, view.Sheet, view.ElapsedSeconds
				if view.Status != "starting" {
					row.StartedAt = view.StartedAt.UTC().Format(time.RFC3339)
				}
			}
		}
		if err != nil {
			row.Status, row.Problem = "unreadable", err.Error()
		}
		list.Runs = append(list.Runs, row)
	}
	return nil, list, nil
}

func (s *Server) resume(_ context.Context, _ *mcp.CallToolRequest, args RunIDArgs) (*mcp.CallToolResult, Started, error) {
	if args.RunID == "" {
		return nil, Started{}, errors.New("run_id: required; list_runs shows the runs")
	}
	run, err := s.env.OpenRun(args.RunID)
	if err != nil {
		return nil, Started{}, err
	}
	logPath, err := s.env.LaunchResume(cli.ResumeArgs{RunID: run.ID})
	if err != nil {
		return nil, Started{}, err
	}
	return nil, Started{RunID: run.ID, Folder: run.Dir, Log: logPath, Next: "follow it with the status tool, run_id " + run.ID}, nil
}

// Report is the answer of report: the run's report.md, built from its journal as it stands.
type Report struct {
	RunID  string `json:"run_id"`
	Report string `json:"report"`
}

// reportTimeout bounds how long building a report may take, whatever the size of the journal.
const reportTimeout = 30 * time.Second

func (s *Server) report(ctx context.Context, _ *mcp.CallToolRequest, args RunIDArgs) (*mcp.CallToolResult, Report, error) {
	run, err := s.env.OpenRun(args.RunID)
	if err != nil {
		return nil, Report{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, reportTimeout)
	defer cancel()
	rep, err := report.BuildForRun(ctx, run, time.Now())
	if err != nil {
		return nil, Report{}, err
	}
	text := rep.Markdown()
	if len(text) > maxReportBytes {
		// The whole report is in the run folder; the summary block is what a coordinator needs.
		text = "The report is longer than the tool answers with; all of it is in " + run.Path("report.md") + " (harness report writes it). Its summary block:\n\n" + rep.SummaryBlock()
	}
	return nil, Report{RunID: run.ID, Report: capout.Escape(capout.TruncateBytes(text, maxReportBytes), "\n\t")}, nil
}

// VerdictArgs are the arguments of submit_verdict.
type VerdictArgs struct {
	RunID   string `json:"run_id" jsonschema:"the run that waits for a verdict"`
	Round   int    `json:"round" jsonschema:"the judge round the verdict is for: the number status shows as judge_wait.round and request.md names; refused if the run waits for another round"`
	Verdict string `json:"verdict" jsonschema:"APPROVED or CHANGES REQUIRED, exactly"`
	Reasons string `json:"reasons,omitempty" jsonschema:"why; written under the verdict word in verdict.md"`
	Fixes   string `json:"fixes,omitempty" jsonschema:"the text of a fixes.json (format: docs/runsheet.md), only with CHANGES REQUIRED"`
}

// Verdict is the answer of submit_verdict.
type Verdict struct {
	RunID string `json:"run_id"`
	// Folder is the verdict folder the verdict was written to.
	Folder string `json:"verdict_dir"`
	Log    string `json:"log"`
	Next   string `json:"next"`
}

// submitVerdict writes the verdict through engine.SubmitVerdict, the code of `harness verdict`
// (it validates the fix list and takes the run lock, so a run that is driven refuses), and then
// resumes the run in the background.
func (s *Server) submitVerdict(_ context.Context, _ *mcp.CallToolRequest, args VerdictArgs) (*mcp.CallToolResult, Verdict, error) {
	var approved bool
	switch args.Verdict {
	case engine.VerdictApproved:
		approved = true
	case engine.VerdictChangesRequired:
	default:
		return nil, Verdict{}, fmt.Errorf("verdict: must be exactly %q or %q", engine.VerdictApproved, engine.VerdictChangesRequired)
	}
	if args.RunID == "" {
		return nil, Verdict{}, errors.New("run_id: required; list_runs shows the runs, status shows judge_wait")
	}
	if args.Round < 1 {
		return nil, Verdict{}, errors.New("round: required, the number of the judge round (status shows judge_wait.round)")
	}
	if len(args.Reasons) > maxReasonBytes {
		return nil, Verdict{}, fmt.Errorf("reasons: at most %d bytes", maxReasonBytes)
	}
	cfg, err := s.env.LoadConfig("")
	if err != nil {
		return nil, Verdict{}, err
	}
	if len(args.Fixes) > cfg.Limits.FixBytes {
		return nil, Verdict{}, fmt.Errorf("fixes: %d bytes, over limits.fix_bytes (%d)", len(args.Fixes), cfg.Limits.FixBytes)
	}
	run, err := s.env.OpenRun(args.RunID)
	if err != nil {
		return nil, Verdict{}, err
	}
	reasons := capout.Escape(args.Reasons, "\n\t")
	dir, err := engine.SubmitVerdict(run, cfg, args.Round, approved, reasons, []byte(args.Fixes))
	if err != nil {
		return nil, Verdict{}, err
	}
	logPath, err := s.env.LaunchResume(cli.ResumeArgs{RunID: run.ID})
	if err != nil {
		return nil, Verdict{}, fmt.Errorf("the verdict is written to %s but the run did not continue: %w; continue it with the resume tool", dir, err)
	}
	return nil, Verdict{RunID: run.ID, Folder: dir, Log: logPath, Next: "follow the run with the status tool, run_id " + run.ID}, nil
}
