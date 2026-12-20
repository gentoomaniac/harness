package runsheet

import (
	"strings"
	"testing"
	"time"

	"github.com/gentoomaniac/harness/pkg/expect"
)

func TestLoadFullSheet(t *testing.T) {
	sheet, err := Load("testdata/full.yaml", map[string]string{"extra": "1"})
	if err != nil {
		t.Fatalf("Load() = %v", err)
	}
	if sheet.Name != "widget-build" || len(sheet.Steps) != 9 {
		t.Fatalf("name %q, %d steps", sheet.Name, len(sheet.Steps))
	}
	if sheet.Vars["count"] != "3" || sheet.Vars["extra"] != "1" {
		t.Errorf("vars = %v", sheet.Vars)
	}
	if sheet.Report.FailureNames["expect_failed"] != "F3" {
		t.Errorf("failure names = %v", sheet.Report.FailureNames)
	}

	tests, treeClean, fullRun := sheet.Steps[0], sheet.Steps[1], sheet.Steps[2]
	if tests.Timeout.Std() != 90*time.Second || tests.OnFail != OnFailRetry || tests.Retries != 2 {
		t.Errorf("tests: timeout %v, on_fail %q, retries %d", tests.Timeout.Std(), tests.OnFail, tests.Retries)
	}
	if len(tests.KnownFixes["format"]) != 2 || tests.KnownFixes["format"][0].Timeout.Std() != DefaultTimeout {
		t.Errorf("known fixes = %+v", tests.KnownFixes)
	}
	if treeClean.OnFail != OnFailStop || treeClean.Timeout.Std() != DefaultTimeout || !treeClean.Expect.OutputEmpty {
		t.Errorf("tree-clean defaults: %+v", treeClean)
	}
	if fullRun.Poll.Std() != 5*time.Minute || fullRun.Settle.Std() != 30*time.Second || fullRun.Timeout.Std() != 3*time.Hour {
		t.Errorf("full-run durations: %v %v %v", fullRun.Poll.Std(), fullRun.Settle.Std(), fullRun.Timeout.Std())
	}
	if len(fullRun.Fail) != 2 || sheet.Steps[6].Checks[0].NotContains[0] != "FAIL" {
		t.Errorf("patterns given as string or list were not read: %v", fullRun.Fail)
	}
}

func TestLongCommandDefaults(t *testing.T) {
	sheet, err := Parse([]byte(`
name: n
steps:
  - {id: a, kind: long_command, command: c, status: s, done: d}
`), nil)
	if err != nil {
		t.Fatal(err)
	}
	step := sheet.Steps[0]
	if step.Timeout.Std() != DefaultLongCommandTimeout || step.Poll.Std() != DefaultPoll || step.Settle.Std() != DefaultSettle {
		t.Errorf("defaults: %v %v %v", step.Timeout.Std(), step.Poll.Std(), step.Settle.Std())
	}
}

func TestResolveFullSheet(t *testing.T) {
	sheet, err := Load("testdata/full.yaml", nil)
	if err != nil {
		t.Fatal(err)
	}
	captured := map[string]string{"run_id": "r7"}

	full, err := sheet.Steps[2].Resolve(sheet.Vars, captured)
	if err != nil {
		t.Fatalf("Resolve() = %v", err)
	}
	if full.Title != "Full run of widget" || full.Command != "scripts/build widget all --count 3" {
		t.Errorf("title %q, command %q", full.Title, full.Command)
	}
	if !full.Regexes().Done.MatchString("STATUS run=a mode=full 3/3 ok; next: done") {
		t.Error("done regex was not substituted and compiled")
	}
	if got := full.Regexes().StatusID.FindStringSubmatch("STATUS run=abc ok")[1]; got != "abc" {
		t.Errorf("status id = %q", got)
	}
	if full.Regexes().Capture["run_id"] == nil || len(full.Regexes().Fail) != 2 {
		t.Errorf("regexes = %+v", full.Regexes())
	}
	if sheet.Steps[2].Title != "Full run of ${product}" {
		t.Error("Resolve changed the original step")
	}

	commit, err := sheet.Steps[5].Resolve(sheet.Vars, captured)
	if err != nil || commit.Message != "Update widget docs for run r7" || commit.Files[0] != "docs/widget.md" {
		t.Errorf("commit = %+v, err %v", commit, err)
	}

	if _, err := sheet.Steps[5].Resolve(sheet.Vars, nil); err == nil ||
		!strings.Contains(err.Error(), "message: unknown variable ${run_id}") {
		t.Errorf("a variable that was not captured yet must be an error naming the field, got %v", err)
	}
}

func TestExpand(t *testing.T) {
	vars := map[string]string{"a": "1", "empty": ""}
	tests := []struct {
		text, want, wantErr string
	}{
		{text: "plain", want: "plain"},
		{text: "${a}-${a}", want: "1-1"},
		{text: "x${empty}y", want: "xy"},
		{text: "cost $$5 and $${a}", want: "cost $5 and ${a}"},
		{text: `^OK$`, want: `^OK$`},
		{text: `^$`, want: `^$`},
		{text: "$a $ ", want: "$a $ "},
		{text: "literal $${ stays", want: "literal ${ stays"},
		{text: "${missing}", wantErr: "unknown variable ${missing}"},
		{text: "${a", wantErr: "unterminated"},
		{text: "${a-b}", wantErr: "invalid variable name"},
		{text: "${}", wantErr: "invalid variable name"},
	}
	for _, tt := range tests {
		t.Run(tt.text, func(t *testing.T) {
			got, err := Expand(tt.text, vars, nil, false)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Errorf("Expand() error = %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil || got != tt.want {
				t.Errorf("Expand() = %q, %v; want %q", got, err, tt.want)
			}
		})
	}
}

func TestParseErrors(t *testing.T) {
	const ok = "{id: a, kind: command, command: c}"
	tests := []struct {
		name string
		yaml string
		want []string
	}{
		{"empty file", "", []string{"empty"}},
		{"not yaml", "name: [", []string{"yaml"}},
		{"unknown top-level field", "name: n\nsteps: [" + ok + "]\nextra: 1", []string{"field extra not found"}},
		{"unknown step field", "name: n\nsteps:\n  - {id: a, kind: command, command: c, comand: x}", []string{"field comand not found"}},
		{"no name", "steps: [" + ok + "]", []string{"name: required"}},
		{"no steps", "name: n", []string{"steps: at least one"}},
		{"duplicate id", "name: n\nsteps: [" + ok + ", " + ok + "]", []string{`step "a": id: duplicate`}},
		{"missing id", "name: n\nsteps: [{kind: command, command: c}]", []string{"step #1: id: required"}},
		{"bad id", "name: n\nsteps: [{id: a/b, kind: command, command: c}]", []string{`step "a/b": id`}},
		{"unknown kind", "name: n\nsteps: [{id: a, kind: shell}]", []string{`step "a": kind: "shell" is not allowed`}},
		{"bad on_fail", "name: n\nsteps: [{id: a, kind: command, command: c, on_fail: panic}]", []string{`step "a": on_fail: "panic"`}},
		{"retry without retries", "name: n\nsteps: [{id: a, kind: command, command: c, on_fail: retry}]", []string{"on_fail: retry needs retries"}},
		{"negative retries", "name: n\nsteps: [{id: a, kind: command, command: c, retries: -1}]", []string{"retries: must not be negative"}},
		{"bad duration", "name: n\nsteps: [{id: a, kind: command, command: c, timeout: soon}]", []string{`invalid duration "soon"`}},
		{"negative duration", "name: n\nsteps: [{id: a, kind: command, command: c, timeout: -5m}]", []string{"timeout: must not be negative"}},
		{"sandbox value", "name: n\nsteps: [{id: a, kind: command, command: c, sandbox: on}]", []string{`sandbox: "on" is not allowed`}},
		{"bad network", "name: n\nsteps: [{id: a, kind: command, command: c, network: lan}]", []string{`network: "lan" is not one of`}},
		{"image that is an option", "name: n\nsteps: [{id: a, kind: command, command: c, image: --privileged}]", []string{"image: "}},
		{"device with a way up", "name: n\nsteps: [{id: a, kind: command, command: c, devices: [/dev/../etc]}]", []string{"devices[0]"}},
		{"bad device", "name: n\nsteps: [{id: a, kind: command, command: c, devices: [/etc/passwd]}]", []string{"devices[0]"}},
		{"bad memory", "name: n\nsteps: [{id: a, kind: command, command: c, memory_max: lots}]", []string{"memory_max: invalid size"}},
		{"negative pids", "name: n\nsteps: [{id: a, kind: command, command: c, pids_max: -1}]", []string{"pids_max: must not be negative"}},
		{"sandbox field on an edit", "name: n\nsteps: [{id: a, kind: edit, file: f, old: o, network: none}]", []string{"network: not used by kind edit"}},
		{"command missing command", "name: n\nsteps: [{id: a, kind: command}]", []string{`step "a": command: required for kind command`}},
		{"long_command needs fields", "name: n\nsteps: [{id: a, kind: long_command, command: c}]", []string{"status: required", "done: required"}},
		{
			"fresh needs status_id",
			"name: n\nsteps: [{id: a, kind: long_command, command: c, status: s, done: d, fresh: true}]",
			[]string{`step "a": fresh: true requires status_id`},
		},
		{
			"status_id needs one group",
			"name: n\nsteps: [{id: a, kind: long_command, command: c, status: s, done: d, status_id: 'run=\\S+'}]",
			[]string{"status_id: ", "needs exactly 1 group"},
		},
		{"edit needs file and old", "name: n\nsteps: [{id: a, kind: edit}]", []string{"file: required", "old: required"}},
		{"edit_from_words needs fields", "name: n\nsteps: [{id: a, kind: edit_from_words}]", []string{"instruction: required", "files: required", "verify: required for kind edit_from_words"}},
		{"commit needs fields", "name: n\nsteps: [{id: a, kind: commit}]", []string{"files: required", "message: required"}},
		{"judge needs packet", "name: n\nsteps: [{id: a, kind: judge}]", []string{"packet: required"}},
		{"judge needs packet_path", "name: n\nsteps: [{id: a, kind: judge, packet: {command: c}}]", []string{"packet_path: required"}},
		{"verify needs command", "name: n\nsteps: [{id: a, kind: edit, file: f, old: o, verify: {expect: {}}}]", []string{"verify.command: required"}},
		{"bad regex in expect", "name: n\nsteps: [{id: a, kind: command, command: c, expect: {last_line: '('}}]", []string{`step "a": expect: last_line: invalid regex`}},
		{"bad regex in fail", "name: n\nsteps: [{id: a, kind: long_command, command: c, status: s, done: d, fail: ['a', '[']}]", []string{"fail[1]: invalid regex"}},
		{"bad judge check", "name: n\nsteps: [{id: a, kind: judge, packet: {command: c}, checks: [{path: p, contains: '('}]}]", []string{"checks: files[0].contains[0]"}},
		{"capture needs one group", "name: n\nsteps: [{id: a, kind: command, command: c, capture: {v: 'x'}}]", []string{"capture[v]", "needs exactly 1 group"}},
		{"capture on edit", "name: n\nsteps: [{id: a, kind: edit, file: f, old: o, capture: {v: '(x)'}}]", []string{"capture: only command"}},
		{"capture bad name", "name: n\nsteps: [{id: a, kind: command, command: c, capture: {'a-b': '(x)'}}]", []string{`invalid variable name "a-b"`}},
		{"unknown variable", "name: n\nsteps: [{id: a, kind: command, command: 'run ${nope}'}]", []string{`step "a": command: unknown variable ${nope}`}},
		{
			"variable captured by a later step",
			"name: n\nsteps: [{id: a, kind: command, command: 'run ${v}'}, {id: b, kind: command, command: c, capture: {v: '(x)'}}]",
			[]string{`step "a": command: unknown variable ${v}`},
		},
		{"command on an edit", "name: n\nsteps: [{id: a, kind: edit, file: f, old: o, command: c}]", []string{`step "a": command: not used by kind edit`}},
		{"old on a command", "name: n\nsteps: [{id: a, kind: command, command: c, old: o}]", []string{`step "a": old: not used by kind command`}},
		{"status and poll on a command", "name: n\nsteps: [{id: a, kind: command, command: c, status: s, poll: 1m}]", []string{"status: not used", "poll: not used"}},
		{"expect on a commit", "name: n\nsteps: [{id: a, kind: commit, files: [f], message: m, expect: {last_line: x}}]", []string{"expect: not used by kind commit"}},
		{"exit_code zero still counts", "name: n\nsteps: [{id: a, kind: edit, file: f, old: o, expect: {exit_code: 0}}]", []string{"expect: not used by kind edit"}},
		{
			"wrong field inside known_fixes",
			"name: n\nsteps: [{id: a, kind: command, command: c, known_fixes: {f: [{kind: command, command: c, file: x}]}}]",
			[]string{`step "a": known_fixes[f][0]: file: not used by kind command`},
		},
		{"bad vars name", "name: n\nvars: {'a b': 1}\nsteps: [" + ok + "]", []string{`vars: invalid variable name "a b"`}},
		{"unknown failure type", "name: n\nreport: {failure_names: {oops: F9}}\nsteps: [" + ok + "]", []string{`unknown failure type "oops"`}},
		{
			"known_fixes kind not allowed",
			"name: n\nsteps: [{id: a, kind: command, command: c, known_fixes: {f: [{kind: commit, files: [x], message: m}]}}]",
			[]string{`step "a": known_fixes[f][0]: kind: "commit" is not allowed`},
		},
		{
			"known_fixes empty",
			"name: n\nsteps: [{id: a, kind: command, command: c, known_fixes: {f: []}}]",
			[]string{"known_fixes[f]: needs at least one step"},
		},
		{
			"known_fixes step incomplete",
			"name: n\nsteps: [{id: a, kind: command, command: c, known_fixes: {f: [{kind: edit, file: x}]}}]",
			[]string{`step "a": known_fixes[f][0]: old: required`},
		},
		{
			"fix id with path characters",
			"name: n\nsteps: [{id: a, kind: command, command: c, known_fixes: {'../x': [{kind: command, command: c}]}}]",
			[]string{"known_fixes[../x]: the fix id must be"},
		},
		{
			"fix id uppercase",
			"name: n\nsteps: [{id: a, kind: command, command: c, known_fixes: {Fix: [{kind: command, command: c}]}}]",
			[]string{"known_fixes[Fix]: the fix id must be"},
		},
		{
			"step id too long",
			"name: n\nsteps: [{id: " + strings.Repeat("a", 65) + ", kind: command, command: c}]",
			[]string{"id: required, 1-64"},
		},
		{"empty model tool", "name: n\nsteps: [{id: a, kind: command, command: c, model_tools: ['']}]", []string{"model_tools[0]"}},
		{
			"several problems are all reported",
			"name: n\nsteps: [{id: a, kind: command}, {id: b, kind: edit}]",
			[]string{`step "a": command`, `step "b": file`},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Parse([]byte(tt.yaml), nil)
			if err == nil {
				t.Fatal("Parse() = nil, want an error")
			}
			for _, want := range tt.want {
				if !strings.Contains(strings.ToLower(err.Error()), strings.ToLower(want)) {
					t.Errorf("error %q does not contain %q", err, want)
				}
			}
		})
	}
}

func TestOverridesCanDefineVariables(t *testing.T) {
	const sheet = "name: n\nvars: {a: one}\nsteps: [{id: s, kind: command, command: 'x ${a} ${b}'}]"
	if _, err := Parse([]byte(sheet), nil); err == nil {
		t.Fatal("${b} is undefined, want an error")
	}
	parsed, err := Parse([]byte(sheet), map[string]string{"a": "two", "b": "three"})
	if err != nil {
		t.Fatal(err)
	}
	step, err := parsed.Steps[0].Resolve(parsed.Vars, nil)
	if err != nil || step.Command != "x two three" {
		t.Errorf("command = %q, err %v", step.Command, err)
	}
}

func TestLoadMissingFile(t *testing.T) {
	if _, err := Load(t.TempDir()+"/none.yaml", nil); err == nil {
		t.Error("Load() of a missing file = nil, want an error")
	}
}

func TestParseFixList(t *testing.T) {
	list, err := ParseFixList([]byte(`{
		"steps": [
			{"id": "typo", "kind": "edit", "file": "docs/widget.md", "old": "teh", "new": "the", "reason": "typo", "confidence": 0.9},
			{"id": "debug", "kind": "edit", "file": "main.go", "old": "debug := true\n", "new": ""},
			{"id": "words", "kind": "edit_from_words", "instruction": "Rename the widget", "files": ["a.go"],
			 "verify": {"command": "make check", "expect": {"last_line": "^OK$"}}, "timeout": "1m", "on_fail": "escalate"}
		],
		"commit_message": "Fix typos",
		"summary": "an unknown field, ignored"
	}`), 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Steps) != 3 || list.CommitMessage != "Fix typos" {
		t.Fatalf("list = %+v", list)
	}
	typo, debug, words := list.Steps[0], list.Steps[1], list.Steps[2]
	if typo.ID != "typo" || typo.File != "docs/widget.md" || typo.Old != "teh" || typo.New != "the" {
		t.Errorf("typo = %+v", typo)
	}
	if debug.New != "" || debug.Old != "debug := true\n" {
		t.Errorf("a deletion keeps its empty new: %+v", debug)
	}
	if words.Kind != KindEditFromWords || words.Verify == nil || words.Verify.Command != "make check" || words.Files[0] != "a.go" {
		t.Errorf("words = %+v", words)
	}
	if typo.OnFail != OnFailStop || typo.Timeout.Std() != DefaultTimeout {
		t.Errorf("defaults not filled in: %+v", typo)
	}
}

func TestParseFixListDoesNotExpandVariables(t *testing.T) {
	list, err := ParseFixList([]byte(`{"steps": [{"id": "a", "kind": "edit", "file": "f", "old": "${unknown}", "new": "$$"}]}`), 5)
	if err != nil {
		t.Fatal(err)
	}
	if step := list.Steps[0]; step.Old != "${unknown}" || step.New != "$$" {
		t.Errorf("step = %+v: a fix list is data, its text is taken literally", step)
	}
}

func TestParseFixListErrors(t *testing.T) {
	tests := []struct {
		name, json, want string
	}{
		{"not json", `[`, "unexpected end"},
		{"not an object", `{"steps": 3}`, "cannot unmarshal"},
		{"no steps", `{}`, "steps: at least one"},
		{"empty list", `{"steps": []}`, "steps: at least one"},
		{"id missing", `{"steps": [{"kind": "edit", "file": "f", "old": "o", "new": "n"}]}`, "id: required"},
		{"id with a path", `{"steps": [{"id": "../x", "kind": "edit", "file": "f", "old": "o", "new": "n"}]}`, "id: required"},
		{"duplicate id", `{"steps": [{"id": "a", "kind": "edit", "file": "f", "old": "o", "new": "n"}, {"id": "a", "kind": "edit", "file": "f", "old": "p", "new": "q"}]}`, `step "a": id: duplicate`},
		{"kind not allowed", `{"steps": [{"id": "a", "kind": "command", "command": "rm -rf /"}]}`, `step "a": kind: "command" is not allowed here`},
		{"file missing", `{"steps": [{"id": "a", "kind": "edit", "old": "o", "new": "n"}]}`, "file: required"},
		{"old empty", `{"steps": [{"id": "a", "kind": "edit", "file": "f", "old": "", "new": "n"}]}`, "old: required"},
		{"new missing", `{"steps": [{"id": "a", "kind": "edit", "file": "f", "old": "o"}]}`, "new: required"},
		{"new null", `{"steps": [{"id": "a", "kind": "edit", "file": "f", "old": "o", "new": null}]}`, "new: required"},
		{"wrong type", `{"steps": [{"id": "a", "kind": "edit", "file": "f", "old": 1, "new": "n"}]}`, "cannot unmarshal"},
		{"no change", `{"steps": [{"id": "a", "kind": "edit", "file": "f", "old": "o", "new": "o"}]}`, "old and new are the same"},
		{"words without verify", `{"steps": [{"id": "a", "kind": "edit_from_words", "instruction": "i", "files": ["f"]}]}`, "verify: required"},
		{"words without files", `{"steps": [{"id": "a", "kind": "edit_from_words", "instruction": "i", "verify": {"command": "true"}}]}`, "files: required"},
		{"bad regex in verify", `{"steps": [{"id": "a", "kind": "edit_from_words", "instruction": "i", "files": ["f"], "verify": {"command": "true", "expect": {"contains": "("}}}]}`, "invalid"},
		{"known fixes", `{"steps": [{"id": "a", "kind": "edit", "file": "f", "old": "o", "new": "n", "known_fixes": {"x": [{"kind": "command", "command": "c"}]}}]}`, "not allowed in a fix list"},
		{"model tools", `{"steps": [{"id": "a", "kind": "edit", "file": "f", "old": "o", "new": "n", "model_tools": ["x.y"]}]}`, "not allowed in a fix list"},
		{"field of another kind", `{"steps": [{"id": "a", "kind": "edit", "file": "f", "old": "o", "new": "n", "command": "c"}]}`, "command: not used by kind edit"},
		{"message too long", `{"steps": [{"id": "a", "kind": "edit", "file": "f", "old": "o", "new": "n"}], "commit_message": "` + strings.Repeat("x", 1001) + `"}`, "commit_message"},
		{"second step named", `{"steps": [{"id": "a", "kind": "edit", "file": "f", "old": "o", "new": "n"}, {"id": "b", "kind": "edit", "file": "f", "new": "n"}]}`, `step "b": old: required`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := ParseFixList([]byte(tt.json), 10)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("ParseFixList() error = %v, want %q", err, tt.want)
			}
		})
	}
}

func TestParseFixListCapsTheNumberOfSteps(t *testing.T) {
	_, err := ParseFixList([]byte(`{"steps": [{"id": "a", "kind": "edit", "file": "f", "old": "o", "new": "n"}, {"id": "b", "kind": "edit", "file": "f", "old": "o", "new": "n"}]}`), 1)
	if err == nil || !strings.Contains(err.Error(), "2 steps are more than the limit of 1") {
		t.Errorf("error = %v", err)
	}
}

func TestCapturedValuesAreQuotedInRegexesOnly(t *testing.T) {
	const sheetYAML = `
name: n
vars: {plain: 'a.c'}
steps:
  - id: first
    kind: command
    command: run
    capture: {ver: '^v(\S+)$'}
  - id: second
    kind: long_command
    command: 'deploy ${ver} ${plain}'
    status: 'status ${ver}'
    status_id: '^id=(${ver})$'
    done: '^done ${ver} ${plain}$'
    fail: ['^FAIL ${ver}']
    capture: {again: '^got ${ver} (\d+)$'}
    expect:
      last_line: '^OK ${ver}$'
      contains: ['${ver}']
      not_contains: ['bad ${ver}']
      files: [{path: 'out-${ver}.txt', contains: ['${ver}'], not_contains: ['${ver}x']}]
  - id: third
    kind: edit
    file: 'f-${ver}'
    old: '${ver}'
    new: '${ver}!'
    verify:
      command: 'check ${ver}'
      expect: {last_line: '^${ver}$'}
`
	sheet, err := Parse([]byte(sheetYAML), nil)
	if err != nil {
		t.Fatal(err)
	}
	const ver = "1.2(rc)"
	quoted := `1\.2\(rc\)`
	captured := map[string]string{"ver": ver}

	second, err := sheet.Steps[1].Resolve(sheet.Vars, captured)
	if err != nil {
		t.Fatalf("Resolve() = %v", err)
	}
	if second.Command != "deploy "+ver+" a.c" || second.Status != "status "+ver {
		t.Errorf("plain fields must hold the captured value as is: %q, %q", second.Command, second.Status)
	}
	if second.Expect.Files[0].Path != "out-"+ver+".txt" {
		t.Errorf("file path must be plain: %q", second.Expect.Files[0].Path)
	}
	for field, got := range map[string]string{
		"status_id": second.StatusID, "done": second.Done, "fail": second.Fail[0],
		"capture": second.Capture["again"], "last_line": second.Expect.LastLine,
		"contains": second.Expect.Contains[0], "not_contains": second.Expect.NotContains[0],
		"files.contains": second.Expect.Files[0].Contains[0], "files.not_contains": second.Expect.Files[0].NotContains[0],
	} {
		if !strings.Contains(got, quoted) {
			t.Errorf("%s = %q, want the quoted capture %q in it", field, got, quoted)
		}
	}
	if want := "^done " + quoted + " a.c$"; second.Done != want {
		t.Errorf("done = %q, want %q (vars stay unquoted)", second.Done, want)
	}
	re := second.Regexes().Done
	if !re.MatchString("done "+ver+" abc") || re.MatchString("done 1x2(rc) abc") {
		t.Error("the quoted capture must match literally, not as a pattern")
	}

	third, err := sheet.Steps[2].Resolve(sheet.Vars, captured)
	if err != nil {
		t.Fatal(err)
	}
	if third.File != "f-"+ver || third.Old != ver || third.New != ver+"!" || third.Verify.Command != "check "+ver ||
		third.Verify.Expect.LastLine != "^"+quoted+"$" {
		t.Errorf("third = %+v", third)
	}
}

func TestSpecLongCommandExample(t *testing.T) {
	sheet, err := Parse([]byte(`
name: spec
vars: {target: site}
steps:
  - id: full-run
    title: Full run
    kind: long_command
    command: scripts/runner site all --full --extra a,b,c
    status: scripts/runner site status
    done: '^STATUS run=\S+ mode=full 11/11 ok; next: done$'
    fail: ['^STATUS run=\S+ STALE', '^\S+ +FAIL']
    expect: {last_line: '^OK run=\S+ mode=full stages=11/11$'}
    timeout: 3h
    on_fail: escalate
`), nil)
	if err != nil {
		t.Fatal(err)
	}
	step, err := sheet.Steps[0].Resolve(sheet.Vars, nil)
	if err != nil {
		t.Fatal(err)
	}
	re := step.Regexes()
	if !re.Done.MatchString("STATUS run=20261219-1 mode=full 11/11 ok; next: done") ||
		re.Done.MatchString("STATUS run=1 mode=full 10/11 ok; next: done") {
		t.Error("done pattern")
	}
	statusBlock := "STATUS run=1 RUNNING\nstage_3   FAIL\n"
	if !re.Fail[1].MatchString(statusBlock) || re.Fail[0].MatchString(statusBlock) ||
		!re.Fail[0].MatchString("STATUS run=1 STALE") {
		t.Error("fail patterns")
	}
	if err := step.Expect.Compile(); err != nil {
		t.Fatal(err)
	}
	out := expect.Check(step.Expect, expect.Result{Output: "stage 1\nOK run=7 mode=full stages=11/11\n"}, t.TempDir())
	bad := expect.Check(step.Expect, expect.Result{Output: "OK run=7 mode=full stages=10/11\n"}, t.TempDir())
	if !out.OK() || bad.OK() {
		t.Errorf("expect: good = %v, bad = %v", out, bad)
	}
}

func TestThenMustBeOnTheLastStep(t *testing.T) {
	_, err := Parse([]byte("name: n\nsteps:\n  - {id: a, kind: apply_fixes, then: next.yaml}\n  - {id: b, kind: command, command: c}\n"), nil)
	if err == nil || !strings.Contains(err.Error(), "must be the last one") {
		t.Errorf("error = %v", err)
	}
}

func TestCommandSandboxFields(t *testing.T) {
	sheet, err := Parse([]byte("name: n\nsteps: [{id: a, kind: command, command: c, sandbox: off, image: localhost/x:1, network: pasta, devices: [/dev/dri], memory_max: 2G, pids_max: 9, cpus: 1.5}]"), nil)
	if err != nil {
		t.Fatal(err)
	}
	step := sheet.Steps[0]
	if step.Sandbox != SandboxOff || step.Image != "localhost/x:1" || step.Network != "pasta" || step.Devices[0] != "/dev/dri" ||
		step.MemoryMax != "2G" || step.PidsMax != 9 || step.CPUs != 1.5 {
		t.Errorf("step = %+v", step)
	}
}
