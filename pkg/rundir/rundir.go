// Package rundir is the run folder (design.md §9): where a run keeps its state, its event log,
// its command output and its incidents, and the lock that lets one process drive it.
package rundir

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/gentoomaniac/harness/pkg/pathguard"
)

// subdirs every run folder has.
var subdirs = []string{"outputs", "model", "incidents", "judge", "fixes"}

const (
	harnessDir = "harness"
	// runsDir is where runs live, below the workspace root.
	runsDir = harnessDir + "/runs"
	// idLayout makes ids that sort by time.
	idLayout = "20060102-150405"

	stateFile  = "state.json"
	eventsFile = "events.jsonl"
	lockFile   = "lock"
)

// Run is one run folder. It is a handle: state and events are read and written through it.
type Run struct {
	// ID names the folder, e.g. 20261219-103000 (with -2, -3 when taken in the same second).
	ID string
	// Dir is the absolute path of the folder.
	Dir string

	// root is the real path of the workspace root; CheckIn walks down from it.
	root string
	lock *os.File
}

// Create makes a new run folder below workspaceRoot, named after the current time. deny are the
// workspace's denied paths: the run folder may not lie in one.
func Create(workspaceRoot string, deny []string) (*Run, error) {
	return CreateAt(workspaceRoot, deny, time.Now())
}

// CreateAt is Create with the time the id is made from; a taken id gets a suffix -2, -3, ...
func CreateAt(workspaceRoot string, deny []string, now time.Time) (*Run, error) {
	root, runs, err := runsFolder(workspaceRoot, deny, true)
	if err != nil {
		return nil, err
	}
	base := now.Format(idLayout)
	for n := 1; ; n++ {
		id := base
		if n > 1 {
			id = base + "-" + strconv.Itoa(n)
		}
		// Mkdir does not follow a symlink that already has this name: it fails with ErrExist.
		err := os.Mkdir(filepath.Join(runs, id), 0o700)
		if errors.Is(err, os.ErrExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("create run folder: %w", err)
		}
		run := &Run{ID: id, Dir: filepath.Join(runs, id), root: root}
		for _, sub := range subdirs {
			if err := os.Mkdir(run.Path(sub), 0o700); err != nil {
				return nil, fmt.Errorf("create run folder: %w", err)
			}
		}
		return run, nil
	}
}

// Open returns the existing run with the given id.
func Open(workspaceRoot string, deny []string, id string) (*Run, error) {
	if id == "" || id != filepath.Base(id) || id == "." || id == ".." {
		return nil, fmt.Errorf("invalid run id %q", id)
	}
	root, runs, err := runsFolder(workspaceRoot, deny, false)
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(runs, id)
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() {
		return nil, fmt.Errorf("run %s not found in %s (a symlink is not a run folder)", id, runs)
	}
	if err := makePrivate(dir); err != nil {
		return nil, fmt.Errorf("make run %s private: %w", id, err)
	}
	return &Run{ID: id, Dir: dir, root: root}, nil
}

// makePrivate sets folders below dir (and dir) to 0700 and files to 0600, for runs made before
// run folders were private. Every entry is opened with O_NOFOLLOW and changed through its fd,
// so a symlink put into the run folder is neither followed nor changed. A file with more than one
// hard link is left alone too, because its other names may lie outside the run; so are other kinds
// of entries.
func makePrivate(dir string) error {
	fd, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	return makeDirPrivate(os.NewFile(uintptr(fd), dir))
}

// makeDirPrivate closes dir when it is done.
func makeDirPrivate(dir *os.File) error {
	defer dir.Close()
	if err := dir.Chmod(0o700); err != nil {
		return err
	}
	names, err := dir.Readdirnames(-1)
	if err != nil {
		return err
	}
	for _, name := range names {
		// O_NONBLOCK: a FIFO named like a file must not block the open.
		fd, err := unix.Openat(int(dir.Fd()), name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
		// A symlink, or a name that went away since it was listed: a run that is still writing
		// makes and renames files (state.json is written through a temporary one).
		if errors.Is(err, unix.ELOOP) || errors.Is(err, unix.ENOENT) {
			continue
		}
		if err != nil {
			return err
		}
		entry := os.NewFile(uintptr(fd), name)
		info, err := entry.Stat()
		switch {
		case err != nil:
			entry.Close()
			return err
		case info.IsDir():
			err = makeDirPrivate(entry)
		case info.Mode().IsRegular() && linkCount(info) == 1:
			err = entry.Chmod(0o600)
			entry.Close()
		default:
			entry.Close()
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// linkCount returns the number of hard links of a file. When the platform does not say, it
// returns 2, so the caller treats the file as linked and leaves it alone.
func linkCount(info os.FileInfo) uint64 {
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		return uint64(st.Nlink)
	}
	return 2
}

// runsFolder returns the real path of the workspace root and of harness/runs below it, made when
// create is set. harness/ and harness/runs/ must be real directories (no symlinks) that lie
// inside the root and outside the deny list: the harness writes to this folder, so a link there
// could send its writes anywhere. All checks run before anything is created, so a refused
// workspace is left untouched.
func runsFolder(workspaceRoot string, deny []string, create bool) (root, runs string, err error) {
	guard, err := pathguard.New(workspaceRoot, deny)
	if err != nil {
		return "", "", err
	}
	if root, err = filepath.EvalSymlinks(workspaceRoot); err != nil {
		return "", "", err
	}
	runs = filepath.Join(root, filepath.FromSlash(runsDir))

	// The parts that exist must be real directories; once one is missing, the rest is too.
	var missing []string
	dir := root
	for _, part := range strings.Split(runsDir, "/") {
		dir = filepath.Join(dir, part)
		info, err := os.Lstat(dir)
		if errors.Is(err, os.ErrNotExist) {
			missing = append(missing, dir)
			continue
		}
		if err != nil {
			return "", "", fmt.Errorf("runs folder: %w", err)
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return "", "", fmt.Errorf("runs folder: %s must be a real directory, not a symlink or file", dir)
		}
	}
	// The guard resolves a path that does not exist yet through its nearest existing parent.
	resolved, err := guard.Resolve(runs)
	if err != nil {
		return "", "", fmt.Errorf("runs folder: %w", err)
	}
	if resolved != runs {
		return "", "", fmt.Errorf("runs folder: %s resolves to %s", runs, resolved)
	}
	if len(missing) > 0 && !create {
		return "", "", fmt.Errorf("runs folder: %s does not exist", missing[0])
	}
	for _, dir := range missing {
		if err := os.Mkdir(dir, 0o755); err != nil {
			return "", "", fmt.Errorf("runs folder: %w", err)
		}
	}
	return root, runs, nil
}

// List returns the ids of all runs, oldest first. A workspace without runs has none.
func List(workspaceRoot string) ([]string, error) {
	entries, err := os.ReadDir(filepath.Join(workspaceRoot, runsDir))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, entry := range entries {
		if entry.IsDir() {
			ids = append(ids, entry.Name())
		}
	}
	sort.Slice(ids, func(i, j int) bool { return idLess(ids[i], ids[j]) })
	return ids, nil
}

// idLess orders ids by their time, then by their suffix as a number (-10 follows -2).
func idLess(a, b string) bool {
	timeA, suffixA := splitID(a)
	timeB, suffixB := splitID(b)
	if timeA != timeB {
		return timeA < timeB
	}
	return suffixA < suffixB
}

// splitID returns the time part of an id and its suffix number (1 when there is none).
func splitID(id string) (timePart string, suffix int) {
	timePart = id
	if len(id) > len(idLayout) {
		timePart = id[:len(idLayout)]
		suffix, _ = strconv.Atoi(strings.TrimPrefix(id[len(idLayout):], "-"))
	}
	if suffix == 0 {
		suffix = 1
	}
	return timePart, suffix
}

// Latest returns the newest run, or an error if there is none.
func Latest(workspaceRoot string, deny []string) (*Run, error) {
	ids, err := List(workspaceRoot)
	if err != nil {
		return nil, err
	}
	if len(ids) == 0 {
		return nil, fmt.Errorf("no runs in %s", filepath.Join(workspaceRoot, runsDir))
	}
	return Open(workspaceRoot, deny, ids[len(ids)-1])
}

// WorkspaceRoot is the real path of the workspace the run lives in.
func (r *Run) WorkspaceRoot() string { return r.root }

// Path joins parts to the run folder.
func (r *Run) Path(parts ...string) string {
	return filepath.Join(append([]string{r.Dir}, parts...)...)
}

// OutputPath is the file for the output of one attempt of a step, e.g. outputs/build-2.log.
// ext includes the dot (".log", ".exit").
func (r *Run) OutputPath(stepID string, attempt int, ext string) string {
	return r.Path("outputs", stepID+"-"+strconv.Itoa(attempt)+ext)
}

// NextModelPath is the file for the next model call of a step, model/<step>-<n>.json, with n
// counting the calls of the step from 1. The file is not created.
func (r *Run) NextModelPath(stepID string) (string, error) {
	entries, err := os.ReadDir(r.Path("model"))
	if err != nil {
		return "", err
	}
	last := 0
	for _, entry := range entries {
		rest, hasPrefix := strings.CutPrefix(entry.Name(), stepID+"-")
		number, hasSuffix := strings.CutSuffix(rest, ".json")
		if n, err := strconv.Atoi(number); hasPrefix && hasSuffix && err == nil {
			last = max(last, n)
		}
	}
	return r.Path("model", fmt.Sprintf("%s-%d.json", stepID, last+1)), nil
}

// CheckIn fails unless path is a file directly in the run's subfolder sub (say "outputs"), so
// that no name taken from a sheet or a model can make the harness write elsewhere. It also
// looks at the folders themselves: every component from the workspace root down to the
// subfolder must be a real directory, not a symlink, so a link swapped in for the run folder
// or a subfolder cannot redirect a write either. (A swap between this check and the use is
// not caught; CreateFile refuses a link at the file itself.)
func (r *Run) CheckIn(sub, path string) error {
	if filepath.Dir(path) != r.Path(sub) || filepath.Base(path) == "." || filepath.Base(path) == ".." {
		return fmt.Errorf("%s is not a file in the run folder's %s/", path, sub)
	}
	rel, err := filepath.Rel(r.root, filepath.Dir(path))
	if err != nil || r.root == "" {
		return fmt.Errorf("%s is not inside the workspace", path)
	}
	dir := r.root
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		dir = filepath.Join(dir, part)
		info, err := os.Lstat(dir)
		if err != nil {
			return fmt.Errorf("check %s: %w", dir, err)
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return fmt.Errorf("%s must be a real directory, not a symlink or file", dir)
		}
	}
	return nil
}

// CreateFile creates the new file of an attempt for writing. It fails if the file exists
// already, also as a symlink, so the harness never writes through a link or into a leftover
// file. Call CheckIn first.
func CreateFile(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
}

// NewIncidentPath returns the path for the next incident file, incidents/<n>-<step>.md, with n
// counting the incidents of this run from 1. The file is not created.
func (r *Run) NewIncidentPath(stepID string) (string, error) {
	entries, err := os.ReadDir(r.Path("incidents"))
	if err != nil {
		return "", err
	}
	return r.Path("incidents", fmt.Sprintf("%02d-%s.md", len(entries)+1, stepID)), nil
}

// Lock takes the exclusive lock of the run without waiting, and keeps it until Unlock or the end
// of the process. A second locker, in this or another process, gets an error that says so.
func (r *Run) Lock() error {
	if r.lock != nil {
		return nil
	}
	file, err := os.OpenFile(r.Path(lockFile), os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return fmt.Errorf("open lock: %w", err)
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		file.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return fmt.Errorf("run %s is locked by another harness process", r.ID)
		}
		return fmt.Errorf("lock run %s: %w", r.ID, err)
	}
	r.lock = file
	return nil
}

// Locked reports whether a process holds the run's lock, so whether a harness is driving the
// run. It never creates the lock file and takes the lock only for the instant of the probe
// (shared, so two probes do not collide), which a starting driver can notice as a failed
// Lock only if it starts in that instant.
func (r *Run) Locked() bool {
	if r.lock != nil {
		return true
	}
	file, err := os.OpenFile(r.Path(lockFile), os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return false
	}
	defer file.Close()
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_SH|syscall.LOCK_NB); err != nil {
		return errors.Is(err, syscall.EWOULDBLOCK)
	}
	return false
}

// Unlock releases the lock; it does nothing if the run is not locked.
func (r *Run) Unlock() {
	if r.lock != nil {
		r.lock.Close() // closing the descriptor drops the flock
		r.lock = nil
	}
}

// openRegular opens a file for reading if it is a regular file and not a symlink: a link or a
// FIFO put in a run folder is refused, not followed or waited on.
func openRegular(path string) (*os.File, error) {
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	info, err := file.Stat()
	if err == nil && !info.Mode().IsRegular() {
		err = fmt.Errorf("%s is not a regular file", path)
	}
	if err != nil {
		file.Close()
		return nil, err
	}
	return file, nil
}

// ReadRegularFile reads a regular file that is not a symlink, and refuses one longer than
// maxBytes. Use it for files that a run or a project could have swapped for something else.
func ReadRegularFile(path string, maxBytes int64) ([]byte, error) {
	file, err := openRegular(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	return ReadAllBounded(file, path, maxBytes)
}

// ReadAllBounded reads r to its end and fails if it is longer than maxBytes; name is for the
// error message.
func ReadAllBounded(r io.Reader, name string, maxBytes int64) ([]byte, error) {
	content, err := io.ReadAll(io.LimitReader(r, maxBytes+1))
	if err == nil && int64(len(content)) > maxBytes {
		err = fmt.Errorf("%s is longer than %d bytes", name, maxBytes)
	}
	return content, err
}

// WriteFileAtomically writes through a temp file in the same folder, fsyncs it and renames it,
// so a reader sees the old or the new content, also after a crash. The new file gets mode. The
// state, the incident files and `edit` steps are written this way.
func WriteFileAtomically(path string, content []byte, mode os.FileMode) error {
	temp, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".tmp*")
	if err != nil {
		return err
	}
	defer os.Remove(temp.Name())
	if err := temp.Chmod(mode); err != nil {
		temp.Close()
		return err
	}
	if _, err := temp.Write(content); err != nil {
		temp.Close()
		return err
	}
	if err := temp.Sync(); err != nil {
		temp.Close()
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	if err := os.Rename(temp.Name(), path); err != nil {
		return err
	}
	return SyncDir(filepath.Dir(path))
}

// SyncDir fsyncs a folder, so the names made in it (files, subfolders) survive a crash.
func SyncDir(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

// HarnessFolder is the folder below the workspace root that holds everything the harness
// itself keeps: the runs, with their state, verdicts and backups.
func HarnessFolder(workspaceRoot string) string {
	return filepath.Join(workspaceRoot, harnessDir)
}
