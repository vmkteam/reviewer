// Package file writes the config files a person edits too: whole or not at
// all, through their links, with the mode they had, and not over a change
// made since they were read — as far as a check just before the write can
// tell: a write between the check and the rename is still lost. Lock makes
// processes take turns at what a check cannot guard, a start of a service.
package file

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// ErrChanged is a file that changed after it was read: someone wrote it
// since, and writing over it would lose their change.
var ErrChanged = errors.New("the file changed since it was read")

// ErrOutside is a file of a repository that is a link out of it: the link may
// have come with the repository, and a write would go to a file of someone's.
var ErrOutside = errors.New("a link out of the repository")

// readMax is how big a file Read takes: far over any config.
const readMax = 64 << 20

// Read is the file at path; a missing one is nil, without an error. The files
// of a project come with its repository: one that is no regular file — a link
// to a device or a pipe, which would be read without end — or is over readMax
// is an error.
func Read(path string) ([]byte, error) {
	data, err := ReadExisting(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}

	return data, err
}

// ReadExisting is Read with an error of fs.ErrNotExist for a missing file.
func ReadExisting(path string) ([]byte, error) {
	// Opened first and looked at then: another file may take the path between
	// the two. The open of a pipe would wait for a writer.
	f, err := os.OpenFile(path, os.O_RDONLY|nonblock, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	info, err := f.Stat()
	switch {
	case err != nil:
		return nil, err
	case !info.Mode().IsRegular():
		return nil, fmt.Errorf("%s: not a regular file", path)
	case info.Size() > readMax:
		return nil, fmt.Errorf("%s: %d bytes, over %d", path, info.Size(), readMax)
	}
	// Room for the whole of it at once, as os.ReadFile makes; the limit is for
	// a file that grows.
	buf := bytes.NewBuffer(make([]byte, 0, info.Size()+bytes.MinRead))
	if _, err = buf.ReadFrom(io.LimitReader(f, readMax+1)); err != nil {
		return nil, err
	}
	if buf.Len() > readMax {
		return nil, fmt.Errorf("%s: over %d bytes", path, readMax)
	}

	return buf.Bytes(), nil
}

// Snapshot is a file as it was read: Data at Path, nil for no file. It
// writes the file back only over itself, and tells a file that did not
// change from one that did.
type Snapshot struct {
	Path string
	Data []byte
}

// Load reads the file at path; a missing one is a snapshot without Data.
func Load(path string) (Snapshot, error) {
	data, err := Read(path)
	if err != nil {
		return Snapshot{}, err
	}

	return Snapshot{Path: path, Data: data}, nil
}

// Save writes data to path as the function Save does, checking that the
// file still holds Data when path is Path; Data is then what it wrote.
func (s *Snapshot) Save(path string, data []byte) (bool, error) {
	changed, err := Save(path, data, path == s.Path, s.Data)
	if err == nil && path == s.Path {
		s.Data = data
	}

	return changed, err
}

// Wrap is err of a Save to path in the words of the package that wrote what:
// ErrChanged as its own changed and ErrOutside as its own outside, which its
// callers can tell.
func Wrap(err error, what, path string, changed, outside error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, ErrChanged):
		return fmt.Errorf("%w: %s", changed, path)
	case errors.Is(err, ErrOutside):
		return fmt.Errorf("%w: %s: %w", outside, what, err)
	}

	return fmt.Errorf("%s: %w", what, err)
}

// Save writes data to path when it changed and reports whether it did. A
// harness watches its config and reloads it on a write, so an equal file is
// left alone. With check, the file must still hold read — what was read
// before, nil for no file — or Save refuses with ErrChanged. A link is
// followed, to a file not there yet too, but not out of the repository path is
// in: such a link may have come with the repository. An old file keeps its
// mode — one others may read stays so, which matters before a secret goes in;
// a new one is 0600.
func Save(path string, data []byte, check bool, read []byte) (bool, error) {
	target := Target(path)
	if err := inside(path, target); err != nil {
		return false, err
	}
	old, err := Read(target)
	if err != nil {
		return false, err
	}
	if check && !bytes.Equal(old, read) {
		return false, fmt.Errorf("%w: %s", ErrChanged, path)
	}
	if old != nil && bytes.Equal(old, data) {
		return false, nil
	}
	mode := fs.FileMode(0o600)
	if info, err := os.Stat(target); err == nil {
		mode = info.Mode().Perm()
	}
	if err := Replace(target, data, mode); err != nil {
		return false, err
	}

	return true, nil
}

// Remove removes the file at path, which must still hold read, or it refuses
// with ErrChanged. A link at path itself goes, and what it leads to stays; a
// directory on the way to path that leads out of the repository path is in is
// ErrOutside, as for Save.
func Remove(path string, read []byte) error {
	dir, err := Real(filepath.Dir(path))
	if err != nil {
		return err
	}
	entry := filepath.Join(dir, filepath.Base(path))
	if err = inside(path, entry); err != nil {
		return err
	}
	old, err := ReadExisting(entry)
	if err != nil {
		return err
	}
	if !bytes.Equal(old, read) {
		return fmt.Errorf("%w: %s", ErrChanged, path)
	}

	return os.Remove(entry)
}

// inside refuses a target of the file path outside the git checkout path is
// in, ErrOutside; that of a worktree is its main one too, where a person links
// the settings of all. Each directory of path counts where it really is: one
// may be a link into a checkout, or out of it. Outside git, and in a home
// directory that is a checkout itself, the links are the person's own: a
// config kept among the dotfiles.
func inside(path, target string) error {
	abs, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	dir, err := realParent(target)
	if err != nil {
		return err
	}
	home, _ := os.UserHomeDir()
	home = realOf(home)
	for d := filepath.Dir(abs); ; d = filepath.Dir(d) {
		// One not there yet has no checkout of its own: its parent tells.
		if at := realOf(d); at != "" {
			root, ok := GitRoot(at)
			if ok && root != home && !under(root, dir) && !under(realOf(WorktreeMain(filepath.Join(root, ".git"))), dir) {
				return fmt.Errorf("%w: %s is in %s, and leads to %s", ErrOutside, path, root, filepath.Join(dir, filepath.Base(target)))
			}
		}
		if filepath.Dir(d) == d {
			return nil
		}
	}
}

// realOf is path with its links resolved, empty for none.
func realOf(path string) string {
	resolved, _ := filepath.EvalSymlinks(path) // of "" it is ""

	return resolved
}

// under tells dir under root, or root itself; an empty root has none.
func under(root, dir string) bool {
	rel, err := filepath.Rel(root, dir)

	return root != "" && err == nil && filepath.IsLocal(rel)
}

// realParent is the directory of the file path with its links resolved, as
// far as it is there: the rest is still to be made, and has no links.
func realParent(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	rest := ""
	for d := filepath.Dir(abs); ; d = filepath.Dir(d) {
		resolved, err := filepath.EvalSymlinks(d)
		if err == nil {
			return filepath.Join(resolved, rest), nil
		}
		if !errors.Is(err, fs.ErrNotExist) || filepath.Dir(d) == d {
			return "", err
		}
		rest = filepath.Join(filepath.Base(d), rest)
	}
}

// Real is path absolute with its links resolved: the path a harness keys a
// project by — /tmp is /private/tmp on macOS. It must exist.
func Real(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}

	return filepath.EvalSymlinks(abs)
}

// GitRoot is the root of the git checkout the absolute directory dir is in:
// the nearest directory from dir up with .git — a directory, or the file of
// a worktree. ok is false outside git.
func GitRoot(dir string) (root string, ok bool) {
	for d := dir; ; d = filepath.Dir(d) {
		if _, err := os.Stat(filepath.Join(d, ".git")); err == nil {
			return d, true
		}
		if filepath.Dir(d) == d {
			return "", false
		}
	}
}

// Same tells two paths of one file: as they are, or their links
// resolved.
func Same(a, b string) bool {
	if a == b {
		return true
	}
	ra, errA := filepath.EvalSymlinks(a)
	rb, errB := filepath.EvalSymlinks(b)

	return errA == nil && errB == nil && ra == rb
}

// WorktreeMain is the root of the main repository of a worktree whose .git
// file is at git: "gitdir: <main>/.git/worktrees/<name>", where commondir
// leads to <main>/.git and gitdir back to git. "" — not read, or not a
// worktree the main repository knows: a .git file is one of the files of a
// project, and one made up would lead the trust to another repository.
func WorktreeMain(git string) string {
	gitdir, ok := readPath(git, "gitdir:")
	if !ok {
		return ""
	}
	common, ok := readPath(filepath.Join(gitdir, "commondir"), "")
	if !ok || filepath.Base(common) != ".git" {
		return "" // a bare main repository has no checkout to trust
	}
	back, ok := readPath(filepath.Join(gitdir, "gitdir"), "")
	if !ok || !Same(back, git) || !Same(filepath.Dir(gitdir), filepath.Join(common, "worktrees")) {
		return ""
	}

	return filepath.Dir(common)
}

// readPath is the path a file of git at name holds after prefix; a relative
// one is from the directory of the file.
func readPath(name, prefix string) (string, bool) {
	b, err := ReadExisting(name)
	if err != nil {
		return "", false
	}
	path, ok := strings.CutPrefix(strings.TrimSpace(string(b)), prefix)
	if path = strings.TrimSpace(path); !ok || path == "" {
		return "", false
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(filepath.Dir(name), path)
	}

	return path, true
}

// FirstOf are, of each directory from root down to dir, the first of names
// that is a regular file there, links followed: the root's first. dir is
// root or below it.
func FirstOf(dir, root string, names []string) []string {
	var files []string
	for d := dir; ; d = filepath.Dir(d) {
		for _, n := range names {
			path := filepath.Join(d, n)
			if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() {
				files = append(files, path)

				break
			}
		}
		if d == root || filepath.Dir(d) == d {
			break
		}
	}
	slices.Reverse(files)

	return files
}

// Target is the file path names through its links, one not there yet
// included: a rename onto the link would put a file in place of the link.
func Target(path string) string {
	for range 40 { // as many links as the kernel follows
		target, err := os.Readlink(path)
		if err != nil {
			return path
		}
		if !filepath.IsAbs(target) {
			target = filepath.Join(filepath.Dir(path), target)
		}
		path = target
	}

	return path
}

// Replace replaces the file at path with data by a rename, creating its
// directory, so that a reader never sees half of it.
func Replace(path string, data []byte, mode fs.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name()) // after the rename, there is nothing to remove
	if _, err := f.Write(data); err != nil {
		return errors.Join(err, f.Close())
	}
	if err := f.Chmod(mode); err != nil {
		return errors.Join(err, f.Close())
	}
	if err := f.Sync(); err != nil { // a crash after the rename keeps the content
		return errors.Join(err, f.Close())
	}
	if err := f.Close(); err != nil {
		return err
	}

	return os.Rename(f.Name(), path)
}
