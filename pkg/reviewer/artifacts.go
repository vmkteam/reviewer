package reviewer

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"os"
)

// Review-run artifact names, shared by every place that must treat them
// specially so the set stays in ONE place: the debug-bundle collector and
// pre-run cleaner (pkg/reviewer/ctl) and the direct runner's diff excludes and
// glob/grep walk skips (pkg/reviewer/direct). A leftover artifact from a
// previous run that slips through any of those channels is presented to the
// model as part of the codebase — review.html even anchors it on the PREVIOUS
// review's findings.

// The session logs runners write into the working tree: the stream of the
// harness, or the transcript of the direct loop.
const (
	ClaudeSessionLog   = "claude-output.json"
	CodexSessionLog    = "codex-output.jsonl"
	OpencodeSessionLog = "opencode-output.jsonl"
	DirectSessionLog   = "direct-output.jsonl"
)

// ReviewArtifactFiles are the fixed-name files reviewctl and its runners write
// into the working tree during a run: the review.json draft and the runner
// session logs.
var ReviewArtifactFiles = []string{"review.json", ClaudeSessionLog, CodexSessionLog, OpencodeSessionLog, DirectSessionLog}

// ReviewArtifactHTML is rendered from the draft after upload. It is cleaned
// before a run and hidden from review tools like the files above, but
// deliberately kept out of debug bundles (it duplicates the uploaded review).
const ReviewArtifactHTML = "review.html"

// ReviewArtifactMDSuffix marks the R*.md review bodies written by runners
// (matched by suffix — the name stem varies per review type and branch).
const ReviewArtifactMDSuffix = ".ai.md"

// errNotRegular is an artifact's name taken by something else, a link first of all.
var errNotRegular = errors.New("not a regular file")

// ReadArtifact reads an artifact in dir. The reviewed checkout is untrusted: a
// link under an artifact's name would put the file it points at, outside of the
// checkout, into a debug bundle.
func ReadArtifact(dir, name string) ([]byte, error) {
	root, err := os.OpenRoot(cmp.Or(dir, "."))
	if err != nil {
		return nil, err
	}
	defer root.Close()
	if err = checkArtifact(root, name); err != nil {
		return nil, err
	}
	return root.ReadFile(name)
}

// OpenArtifact opens an artifact in dir for writing, creating it; flag is
// os.O_TRUNC or os.O_APPEND. Like ReadArtifact, it does not follow a link.
func OpenArtifact(dir, name string, flag int) (*os.File, error) {
	root, err := os.OpenRoot(cmp.Or(dir, "."))
	if err != nil {
		return nil, err
	}
	defer root.Close()
	if err = checkArtifact(root, name); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	return root.OpenFile(name, os.O_CREATE|os.O_WRONLY|flag, 0o644)
}

// WriteArtifact writes an artifact in dir anew, see OpenArtifact.
func WriteArtifact(dir, name string, data []byte) error {
	f, err := OpenArtifact(dir, name, os.O_TRUNC)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	return errors.Join(err, f.Close())
}

func checkArtifact(root *os.Root, name string) error {
	fi, err := root.Lstat(name)
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("%s: %w", name, errNotRegular)
	}
	return nil
}
