package execx

import (
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
)

const (
	regexPrefix    = "re:"
	anyMoreArgs    = "*"
	gitProgram     = "git"
	gitChdirOption = "-C" // the one harmless global git option that takes a separate argument
)

// Policy decides which argv may run: never what the built-in denies name, otherwise only what
// an allowlist pattern matches.
type Policy struct {
	patterns []pattern
}

type pattern struct {
	tokens  []tokenMatcher
	anyMore bool // the pattern ended with "*"
}

// tokenMatcher matches one argv word: a literal, or a regex anchored to the whole word.
type tokenMatcher struct {
	literal string
	regex   *regexp.Regexp
}

func (m tokenMatcher) matches(word string) bool {
	if m.regex != nil {
		return m.regex.MatchString(word)
	}
	return m.literal == word
}

// NewPolicy compiles allowlist patterns. A token is a literal or `re:<regex>` (matched against
// the whole word); a final `*` allows any further arguments, otherwise the length must match.
func NewPolicy(allow [][]string) (*Policy, error) {
	policy := &Policy{}
	for _, tokens := range allow {
		compiled, err := compilePattern(tokens)
		if err != nil {
			return nil, fmt.Errorf("allow pattern %q: %w", tokens, err)
		}
		policy.patterns = append(policy.patterns, compiled)
	}
	return policy, nil
}

func compilePattern(tokens []string) (pattern, error) {
	if len(tokens) == 0 {
		return pattern{}, errors.New("empty pattern")
	}
	compiled := pattern{}
	for i, token := range tokens {
		switch {
		case token == anyMoreArgs && i == len(tokens)-1 && i > 0:
			compiled.anyMore = true
		case token == anyMoreArgs:
			return pattern{}, errors.New(`"*" is only allowed as the last token, after a command`)
		case strings.HasPrefix(token, regexPrefix):
			regex, err := regexp.Compile(`^(?:` + strings.TrimPrefix(token, regexPrefix) + `)$`)
			if err != nil {
				return pattern{}, fmt.Errorf("token %q: %w", token, err)
			}
			compiled.tokens = append(compiled.tokens, tokenMatcher{regex: regex})
		default:
			compiled.tokens = append(compiled.tokens, tokenMatcher{literal: token})
		}
	}
	return compiled, nil
}

// Check returns nil when argv may run, else an error saying why not. The built-in denies are
// checked first and cannot be overridden by the allowlist.
func (p *Policy) Check(argv []string) error {
	if len(argv) == 0 {
		return errors.New("empty command")
	}
	if err := checkBuiltinDenies(argv); err != nil {
		return err
	}
	for _, candidate := range p.patterns {
		if candidate.matches(argv) {
			return nil
		}
	}
	return fmt.Errorf("command %q is not in the allowlist", strings.Join(argv, " "))
}

func (p pattern) matches(argv []string) bool {
	if len(argv) < len(p.tokens) || (!p.anyMore && len(argv) != len(p.tokens)) {
		return false
	}
	for i, matcher := range p.tokens {
		if !matcher.matches(argv[i]) {
			return false
		}
	}
	return true
}

func checkBuiltinDenies(argv []string) error {
	program := filepath.Base(argv[0])
	if reason, denied := deniedPrograms[program]; denied {
		return fmt.Errorf("%s is always denied: %s", program, reason)
	}
	if program == gitProgram {
		return checkGit(argv[1:])
	}
	return nil
}

// checkGit finds the subcommand after the global options, allows only read-only ones, and
// refuses the options that write files or run helper programs.
func checkGit(args []string) error {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !strings.HasPrefix(arg, "-") {
			if !allowedGitSubcommands[arg] {
				return fmt.Errorf("git %s is always denied: only read-only git subcommands run", arg)
			}
			return checkGitSubcommandArgs(arg, args[i+1:])
		}
		switch {
		case isDeniedGitGlobalOption(arg):
			return fmt.Errorf("git option %s is always denied", arg)
		case arg == gitChdirOption:
			i++ // skip the directory
		case harmlessGitGlobalOptions[arg]:
		default:
			return fmt.Errorf("git global option %s is not supported", arg)
		}
	}
	return nil
}

// checkGitSubcommandArgs checks every token, also after a "--". Telling an option operand
// like --format=-- from the end-of-options delimiter would mean parsing each git option, so
// the check stays conservative: a path that looks like a denied option (a file literally
// named --output) is refused too.
func checkGitSubcommandArgs(subcommand string, args []string) error {
	for _, arg := range args {
		if isDeniedGitSubcommandOption(subcommand, arg) {
			return fmt.Errorf("git option %s is always denied (it writes files or runs programs)", arg)
		}
	}
	return nil
}

func isDeniedGitSubcommandOption(subcommand, arg string) bool {
	if strings.HasPrefix(arg, "--") {
		name, _, _ := strings.Cut(arg, "=")
		if strings.HasPrefix(name, "--output") {
			return true
		}
		for _, denied := range deniedGitLongOptions {
			if len(name) >= len("--x") && strings.HasPrefix(denied, name) {
				return true
			}
		}
		return false
	}
	return subcommand == "grep" && strings.HasPrefix(arg, "-") && strings.Contains(arg, deniedGitShortOption)
}

func isDeniedGitGlobalOption(arg string) bool {
	for _, denied := range deniedGitGlobalOptions {
		if arg == denied || strings.HasPrefix(arg, denied+"=") {
			return true
		}
	}
	// -c takes its value glued on too: -cuser.name=x
	return strings.HasPrefix(arg, "-c") && !strings.HasPrefix(arg, "--")
}
