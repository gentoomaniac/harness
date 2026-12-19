package engine

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gentoomaniac/local-harness/pkg/rundir"
)

// commitSheet is a sheet with one commit step.
func commitSheet(files string) string {
	return "name: commit\nsteps:\n  - id: commit\n    kind: commit\n    files: " + files + "\n    message: the message\n"
}

// baseCommit gives the repository a first commit, so later states are not those of a new repo.
func (w *workspace) baseCommit() {
	w.t.Helper()
	w.write("base.txt", "base\n")
	w.git("add", "base.txt")
	w.git("commit", "-q", "-m", "base")
}

func (w *workspace) head() string { return w.git("rev-parse", "HEAD") }

func TestCommitFailsWhenTheIndexHoldsOtherChanges(t *testing.T) {
	ws := newWorkspace(t)
	ws.gitInit()
	ws.baseCommit()
	ws.write("a.txt", "a\n")
	ws.write("b.txt", "b\n")
	ws.git("add", "b.txt") // staged earlier by someone else, not named by the step
	before := ws.head()
	engine, _ := ws.engine(commitSheet("[a.txt]"))
	outcome := mustRun(t, engine)
	if outcome.Reason != "commit_failed" {
		t.Fatalf("outcome = %+v", outcome)
	}
	if ws.head() != before {
		t.Error("a commit was made although the index held a file the step did not name")
	}
	if staged := ws.git("diff", "--cached", "--name-only"); staged != "b.txt" {
		t.Errorf("staged = %q: the step must unstage its own file and leave the other alone", staged)
	}
	if incident := readFile(t, outcome.Incident); !strings.Contains(incident, "b.txt") {
		t.Errorf("incident does not name the unnamed file:\n%s", incident)
	}
}

// Named files may be absolute: they are taken as they are, not joined to the working directory.
func TestCommitAcceptsAbsolutePathsAndRefusesAbsoluteSymlinks(t *testing.T) {
	ws := newWorkspace(t)
	ws.gitInit()
	ws.baseCommit()
	absolute := ws.write("abs.txt", "abs\n")
	engine, _ := ws.engine(commitSheet("['" + absolute + "']"))
	if outcome := mustRun(t, engine); outcome.Status != rundir.StatusDone {
		t.Fatalf("outcome = %+v", outcome)
	}
	if files := ws.git("show", "--name-only", "--format=", "HEAD"); files != "abs.txt" {
		t.Errorf("committed %q", files)
	}

	ws.write("real.txt", "real\n")
	link := filepath.Join(ws.root, "link.txt")
	if err := os.Symlink("real.txt", link); err != nil {
		t.Fatal(err)
	}
	before := ws.head()
	engine, _ = ws.engine(commitSheet("['" + link + "']"))
	if outcome := mustRun(t, engine); outcome.Reason != "commit_failed" || ws.head() != before {
		t.Errorf("an absolute symlink was not refused: %+v", outcome)
	}
}

// A named file somebody staged already is not committed or reset: the step fails and leaves the
// index as it was.
func TestCommitFailsOnAPreStagedNamedFileAndKeepsItStaged(t *testing.T) {
	ws := newWorkspace(t)
	ws.gitInit()
	ws.baseCommit()
	ws.write("a.txt", "staged version\n")
	ws.git("add", "a.txt")
	ws.write("a.txt", "newer version\n") // changed again after staging
	before := ws.head()
	engine, _ := ws.engine(commitSheet("[a.txt]"))
	outcome := mustRun(t, engine)
	if outcome.Reason != "commit_failed" || ws.head() != before {
		t.Fatalf("outcome = %+v", outcome)
	}
	if incident := readFile(t, outcome.Incident); !strings.Contains(incident, "already have staged changes") {
		t.Errorf("incident does not say why:\n%s", incident)
	}
	if staged := ws.git("show", ":a.txt"); staged != "staged version" {
		t.Errorf("the index holds %q: the step overwrote or reset the staged change", staged)
	}
}

func TestCommitReadsPathsLiterally(t *testing.T) {
	ws := newWorkspace(t)
	ws.gitInit()
	ws.baseCommit()
	ws.write("x.txt", "x\n")
	ws.write("*.txt", "star\n")
	engine, _ := ws.engine(commitSheet("['*.txt']"))
	if outcome := mustRun(t, engine); outcome.Status != rundir.StatusDone {
		t.Fatalf("outcome = %+v", outcome)
	}
	if files := ws.git("show", "--name-only", "--format=", "HEAD"); files != "*.txt" {
		t.Errorf("committed %q, want only the file literally named *.txt", files)
	}
}

func TestCommitRefusesWhatIsNotARegularFile(t *testing.T) {
	ws := newWorkspace(t)
	ws.gitInit()
	ws.baseCommit()
	ws.write("dir/inner.txt", "inner\n")
	ws.write("real.txt", "real\n")
	if err := os.Symlink("real.txt", filepath.Join(ws.root, "link.txt")); err != nil {
		t.Fatal(err)
	}
	before := ws.head()
	for _, file := range []string{"dir", "link.txt", "missing.txt"} {
		engine, _ := ws.engine(commitSheet("[" + file + "]"))
		outcome := mustRun(t, engine)
		if outcome.Reason != "commit_failed" {
			t.Errorf("%s: outcome = %+v", file, outcome)
		}
	}
	if ws.head() != before {
		t.Error("a commit was made")
	}
}

func TestCommitRefusesDeniedAndOutsidePaths(t *testing.T) {
	ws := newWorkspace(t)
	ws.gitInit()
	ws.baseCommit()
	ws.write("secret/key.txt", "k\n")
	before := ws.head()
	for _, file := range []string{"secret/key.txt", "../outside.txt", "/etc/hostname"} {
		engine, _ := ws.engine(commitSheet("[" + file + "]"))
		if outcome := mustRun(t, engine); outcome.Reason != "refused" {
			t.Errorf("%s: outcome = %+v", file, outcome)
		}
	}
	if ws.head() != before {
		t.Error("a commit was made")
	}
}

func TestCommitCanDeleteATrackedFile(t *testing.T) {
	ws := newWorkspace(t)
	ws.gitInit()
	ws.baseCommit()
	if err := os.Remove(filepath.Join(ws.root, "base.txt")); err != nil {
		t.Fatal(err)
	}
	engine, _ := ws.engine(commitSheet("[base.txt]"))
	if outcome := mustRun(t, engine); outcome.Status != rundir.StatusDone {
		t.Fatalf("outcome = %+v", outcome)
	}
	if files := ws.git("show", "--name-status", "--format=", "HEAD"); files != "D\tbase.txt" {
		t.Errorf("commit = %q", files)
	}
}

func TestCommitUsesTheConfiguredAuthorWithoutAnyGitConfig(t *testing.T) {
	ws := newWorkspace(t)
	ws.gitInit()
	ws.git("config", "--unset", "user.name")
	ws.git("config", "--unset", "user.email")
	ws.cfg.Git.Author = "Ada L. <ada@example.test>"
	ws.write("a.txt", "a\n")
	engine, _ := ws.engine(commitSheet("[a.txt]"))
	if outcome := mustRun(t, engine); outcome.Status != rundir.StatusDone {
		t.Fatalf("outcome = %+v", outcome)
	}
	if who := ws.git("log", "-1", "--format=%an <%ae> / %cn <%ce>"); who != "Ada L. <ada@example.test> / Ada L. <ada@example.test>" {
		t.Errorf("author = %q", who)
	}
}
