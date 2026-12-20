// Package tools holds the few tools a model may call (R5, design.md §6): read_excerpt, edit and
// finish_step. No tool starts a command. The file tools only touch the files the step names,
// inside the workspace and outside the deny list, and open them in a way that a symlink swapped
// in while the tool runs cannot redirect (design.md §7).
package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/gentoomaniac/harness/pkg/model"
	"github.com/gentoomaniac/harness/pkg/pathguard"
)

// Tool is a model tool and the code behind it. Run's error text goes back to the model as the
// tool's answer, so it says what to do differently.
type Tool struct {
	Def model.ToolDef
	Run func(ctx context.Context, arguments json.RawMessage) (string, error)
	// External is true for a tool that runs outside the harness (an MCP tool); its calls are
	// events of their own.
	External bool
}

// Files is what the file tools may touch: the files a step names. Make it with NewFiles; the
// zero value offers no file tool.
type Files struct {
	Guard   *pathguard.Guard
	WorkDir string
	// MaxLines and MaxBytes cap what read_excerpt returns (limits.output_lines/_bytes).
	MaxLines, MaxBytes int
	// MaxFileBytes is the largest file the edit tool changes (limits.fix_bytes).
	MaxFileBytes int64

	// named are the step's files as the sheet writes them, for messages.
	named []string
	// allowed holds the named files that may be touched, as paths relative to the workspace
	// root with symlinks resolved.
	allowed map[string]bool
}

// NewFiles allows the files named, as the sheet writes them, relative to workDir. A named file
// that is a symlink, or lies behind one, is not allowed, and neither is the file the link
// points to: otherwise the link's name would stand for its target. A file that is outside the
// workspace or denied is not allowed either; the tools tell why when the model asks for it.
func NewFiles(guard *pathguard.Guard, workDir string, named []string, maxLines, maxBytes int, maxFileBytes int64) Files {
	files := Files{Guard: guard, WorkDir: workDir, MaxLines: maxLines, MaxBytes: maxBytes, MaxFileBytes: maxFileBytes, named: named, allowed: map[string]bool{}}
	for _, name := range named {
		rel, err := guard.Rel(workDir, name)
		if err == nil && guard.CheckNoSymlinks(workDir, name) == nil {
			files.allowed[rel] = true
		}
	}
	return files
}

// resolveNamed returns the path of file relative to the workspace root, if the step names it.
// The checks here give the model a clear error; the file is then opened with OpenBeneath, which
// does not depend on them still being true.
func (f Files) resolveNamed(file string) (string, error) {
	rel, err := f.Guard.Rel(f.WorkDir, file)
	if err != nil {
		return "", err
	}
	if err := f.Guard.CheckNoSymlinks(f.WorkDir, file); err != nil {
		return "", err
	}
	if !f.allowed[rel] {
		return "", fmt.Errorf("%s is not one of the files this step names (%s)", file, strings.Join(f.named, ", "))
	}
	return rel, nil
}

// openRead opens the file at rel (see resolveNamed) for reading. It must be a regular file; a
// FIFO is opened without blocking and then refused.
func (f Files) openRead(rel string) (*os.File, error) {
	root, err := f.Guard.OpenRoot()
	if err != nil {
		return nil, err
	}
	file, err := pathguard.OpenBeneath(root, rel, os.O_RDONLY|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	if info, err := file.Stat(); err != nil || !info.Mode().IsRegular() {
		file.Close()
		return nil, fmt.Errorf("%s is not a regular file", rel)
	}
	return file, nil
}

func schema(properties map[string]any, required ...string) json.RawMessage {
	content, err := json.Marshal(map[string]any{"type": "object", "properties": properties, "required": required})
	if err != nil {
		panic(err) // the schema is made of literals
	}
	return content
}
