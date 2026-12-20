package runsheet

import (
	"errors"
	"fmt"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strings"

	"github.com/gentoomaniac/harness/pkg/config"
	"github.com/gentoomaniac/harness/pkg/expect"
	"github.com/gentoomaniac/harness/pkg/sandbox"
)

// stepID and fixID name files in the run folder (logs, exit files), so they are short and
// have no path characters.
var (
	stepID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)
	fixID  = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
)

var allKinds = []Kind{
	KindCommand, KindLongCommand, KindEdit, KindEditFromWords,
	KindCommit, KindReport, KindJudge, KindApplyFixes,
}

// stepRules differ by where a step stands: in a run sheet or in a step's known_fixes.
type stepRules struct {
	kinds  []Kind
	needID bool
}

var (
	sheetStepRules    = stepRules{kinds: allKinds, needID: true}
	knownFixStepRules = stepRules{kinds: []Kind{KindCommand, KindEdit}}
)

// applyDefaults fills the fields a sheet may leave out, also in the steps of known_fixes.
func (s *Step) applyDefaults() {
	if s.OnFail == "" {
		s.OnFail = OnFailStop
	}
	if s.Timeout == 0 {
		s.Timeout = Duration(DefaultTimeout)
		if s.Kind == KindLongCommand {
			s.Timeout = Duration(DefaultLongCommandTimeout)
		}
	}
	if s.Kind == KindLongCommand {
		if s.Poll == 0 {
			s.Poll = Duration(DefaultPoll)
		}
		if s.Settle == 0 {
			s.Settle = Duration(DefaultSettle)
		}
	}
	for _, steps := range s.KnownFixes {
		for i := range steps {
			steps[i].applyDefaults()
		}
	}
}

// validateStep returns one message per problem with the step's own fields (not the variables
// or regexes, which Resolve checks). Each message starts with where, the step's label.
func validateStep(where string, s Step, rules stepRules) []string {
	var problems []string
	bad := func(field, format string, args ...any) {
		problems = append(problems, fmt.Sprintf("%s: %s: %s", where, field, fmt.Sprintf(format, args...)))
	}

	if rules.needID {
		if !stepID.MatchString(s.ID) {
			bad("id", "required, 1-64 letters, digits, '_' and '-' only (it names files); got %q", s.ID)
		}
	}
	if !slices.Contains(rules.kinds, s.Kind) {
		bad("kind", "%q is not allowed here, use one of %v", s.Kind, rules.kinds)
		return problems
	}

	switch s.OnFail {
	case OnFailStop, OnFailEscalate:
	case OnFailRetry:
		if s.Retries == 0 {
			bad("on_fail", "retry needs retries greater than 0")
		}
	default:
		bad("on_fail", "%q is not one of stop, retry, escalate", s.OnFail)
	}
	if s.Retries < 0 {
		bad("retries", "must not be negative")
	}
	if s.Timeout < 0 {
		bad("timeout", "must not be negative")
	}
	if s.Poll < 0 {
		bad("poll", "must not be negative")
	}
	if s.Settle < 0 {
		bad("settle", "must not be negative")
	}
	for i, tool := range s.ModelTools {
		if tool == "" {
			bad(fmt.Sprintf("model_tools[%d]", i), "must not be empty")
		}
	}

	problems = append(problems, validateKindFields(where, s)...)
	problems = append(problems, validateFieldsBelongToKind(where, s)...)
	problems = append(problems, validateCapture(where, s)...)
	problems = append(problems, validateKnownFixes(where, s)...)
	return problems
}

// commonFields are the YAML names of the fields every kind may use.
var commonFields = []string{
	"id", "title", "kind", "on_fail", "retries", "timeout", "model_tools", "known_fixes", "capture",
}

// kindFields are the fields each kind uses besides the common ones. A field set on a kind that
// doesn't use it is a mistake (an `expect` on an `edit` would never be checked).
var kindFields = map[Kind][]string{
	KindCommand:       {"command", "expect", "sandbox", "image", "network", "devices", "memory_max", "pids_max", "cpus"},
	KindLongCommand:   {"command", "expect", "status", "status_id", "fresh", "done", "fail", "poll", "settle"},
	KindEdit:          {"file", "old", "new", "verify"},
	KindEditFromWords: {"instruction", "files", "anchor", "verify"},
	KindCommit:        {"files", "message"},
	KindReport:        {"summary"},
	KindJudge:         {"packet", "packet_path", "checks"},
	KindApplyFixes:    {"fixes", "commit_message", "verify", "then"},
}

// validateFieldsBelongToKind reports every field that is set but not used by the step's kind.
func validateFieldsBelongToKind(where string, s Step) []string {
	var problems []string
	v := reflect.ValueOf(s)
	for i := range v.NumField() {
		field := v.Type().Field(i)
		name := yamlName(field)
		if !field.IsExported() || v.Field(i).IsZero() {
			continue
		}
		if !slices.Contains(commonFields, name) && !slices.Contains(kindFields[s.Kind], name) {
			problems = append(problems, fmt.Sprintf("%s: %s: not used by kind %s", where, name, s.Kind))
		}
	}
	return problems
}

func validateKindFields(where string, s Step) []string {
	var problems []string
	need := func(field string, present bool) {
		if !present {
			problems = append(problems, fmt.Sprintf("%s: %s: required for kind %s", where, field, s.Kind))
		}
	}

	switch s.Kind {
	case KindCommand:
		need("command", s.Command != "")
		problems = append(problems, validateSandboxFields(where, s)...)
	case KindLongCommand:
		need("command", s.Command != "")
		need("status", s.Status != "")
		need("done", s.Done != "")
		if s.Fresh && s.StatusID == "" {
			problems = append(problems, fmt.Sprintf("%s: fresh: true requires status_id (the job's id in the status line)", where))
		}
	case KindEdit:
		need("file", s.File != "")
		need("old", s.Old != "")
	case KindEditFromWords:
		need("instruction", s.Instruction != "")
		need("files", len(s.Files) > 0)
		if s.Verify == nil {
			problems = append(problems, fmt.Sprintf("%s: verify: required for kind %s: the model's edit is only believed after a command has checked it", where, s.Kind))
		}
	case KindCommit:
		need("files", len(s.Files) > 0)
		need("message", s.Message != "")
	case KindJudge:
		need("packet", s.Packet != nil && s.Packet.Command != "")
		need("packet_path", s.PacketPath != "")
	case KindApplyFixes:
	case KindReport:
	}
	if s.Verify != nil && s.Verify.Command == "" {
		problems = append(problems, fmt.Sprintf("%s: verify.command: required", where))
	}
	return problems
}

// validateSandboxFields checks the per-step sandbox settings of a command step.
func validateSandboxFields(where string, s Step) []string {
	var problems []string
	bad := func(field, format string, args ...any) {
		problems = append(problems, fmt.Sprintf("%s: %s: %s", where, field, fmt.Sprintf(format, args...)))
	}
	if s.Sandbox != "" && s.Sandbox != SandboxOff {
		bad("sandbox", "%q is not allowed; the only value is %q (to run this step on the host)", s.Sandbox, SandboxOff)
	}
	if s.Network != "" && !config.ValidNetwork(s.Network) {
		bad("network", "%q is not one of %s, %s, %s", s.Network, config.NetworkNone, config.NetworkPasta, config.NetworkHost)
	}
	if s.Image != "" {
		if err := sandbox.CheckImageRef(s.Image); err != nil {
			bad("image", "%v", err)
		}
	}
	for i, device := range s.Devices {
		if err := sandbox.CheckDevice(device); err != nil {
			bad(fmt.Sprintf("devices[%d]", i), "%v", err)
		}
	}
	if s.MemoryMax != "" {
		if _, err := sandbox.ParseSize(s.MemoryMax); err != nil {
			bad("memory_max", "%v", err)
		}
	}
	if s.PidsMax < 0 {
		bad("pids_max", "must not be negative")
	}
	if s.CPUs < 0 {
		bad("cpus", "must not be negative")
	}
	return problems
}

func validateCapture(where string, s Step) []string {
	var problems []string
	if len(s.Capture) > 0 && s.Kind != KindCommand && s.Kind != KindLongCommand {
		problems = append(problems, fmt.Sprintf("%s: capture: only command and long_command steps have output to capture from", where))
	}
	for _, name := range slices.Sorted(maps.Keys(s.Capture)) {
		if !variableName.MatchString(name) {
			problems = append(problems, fmt.Sprintf("%s: capture: invalid variable name %q", where, name))
		}
	}
	return problems
}

func validateKnownFixes(where string, s Step) []string {
	var problems []string
	for _, id := range slices.Sorted(maps.Keys(s.KnownFixes)) {
		steps := s.KnownFixes[id]
		fixWhere := fmt.Sprintf("%s: known_fixes[%s]", where, id)
		if !fixID.MatchString(id) {
			problems = append(problems, fixWhere+": the fix id must be 1-64 lowercase letters, digits, '_' and '-' (it names files)")
		}
		if len(steps) == 0 {
			problems = append(problems, fixWhere+": needs at least one step")
		}
		for i, fixStep := range steps {
			problems = append(problems, validateStep(fmt.Sprintf("%s[%d]", fixWhere, i), fixStep, knownFixStepRules)...)
			if len(fixStep.KnownFixes) > 0 {
				problems = append(problems, fmt.Sprintf("%s[%d]: known_fixes: not allowed inside a fix", fixWhere, i))
			}
		}
	}
	return problems
}

// compile compiles the step's regexes (the Expects and the status patterns) and stores them for
// Regexes. Patterns that are only needed by some kinds are skipped when empty.
func (s *Step) compile() error {
	var errs []error
	fail := func(field string, err error) {
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", field, err))
		}
	}

	fail("expect", s.Expect.Compile())
	if s.Verify != nil {
		fail("verify.expect", s.Verify.Expect.Compile())
	}
	if s.Packet != nil {
		fail("packet.expect", s.Packet.Expect.Compile())
	}
	checks := expect.Expect{Files: s.Checks}
	fail("checks", checks.Compile())

	var r Regexes
	var err error
	if s.Done != "" {
		r.Done, err = compileRegex(s.Done, "", 0)
		fail("done", err)
	}
	for i, pattern := range s.Fail {
		re, err := compileRegex(pattern, "(?m)", 0)
		fail(fmt.Sprintf("fail[%d]", i), err)
		r.Fail = append(r.Fail, re)
	}
	if s.StatusID != "" {
		r.StatusID, err = compileRegex(s.StatusID, "", 1)
		fail("status_id", err)
	}
	for _, name := range slices.Sorted(maps.Keys(s.Capture)) {
		if r.Capture == nil {
			r.Capture = map[string]*regexp.Regexp{}
		}
		r.Capture[name], err = compileRegex(s.Capture[name], "(?m)", 1)
		fail("capture["+name+"]", err)
	}
	s.regexes = r

	for _, fixID := range slices.Sorted(maps.Keys(s.KnownFixes)) {
		for i := range s.KnownFixes[fixID] {
			fail(fmt.Sprintf("known_fixes[%s][%d]", fixID, i), s.KnownFixes[fixID][i].compile())
		}
	}
	return errors.Join(errs...)
}

// compileRegex compiles pattern with flags in front. A wantGroups of 0 allows any number of
// groups; otherwise the pattern needs exactly that many.
func compileRegex(pattern, flags string, wantGroups int) (*regexp.Regexp, error) {
	re, err := regexp.Compile(flags + pattern)
	if err != nil {
		return nil, fmt.Errorf("invalid regex %q: %w", pattern, err)
	}
	if wantGroups > 0 && re.NumSubexp() != wantGroups {
		return nil, fmt.Errorf("regex %q needs exactly %d group (the part to read), has %d", pattern, wantGroups, re.NumSubexp())
	}
	return re, nil
}

// stepLabel names a step in error messages: by id, or by position when it has none yet.
func stepLabel(index int, s Step) string {
	if s.ID == "" {
		return fmt.Sprintf("step #%d", index+1)
	}
	return fmt.Sprintf("step %q", s.ID)
}

func joinProblems(problems []string) error {
	if len(problems) == 0 {
		return nil
	}
	return errors.New(strings.Join(problems, "\n"))
}
