// Package record reads what the live tests recorded: files under
// testdata/<release>/ of a test package. A run of a harness is two files at
// the top, <scenario>.jsonl, the stdout, and <scenario>.meta.json, a Meta;
// what a live session gave is in directories by kind — hook, transcript.
//
// The names have no release. The repository keeps the records of one, and a
// new one replaces them; while both are there, or the runs are of one release
// and the sessions of another, a name is of the newest release that has it.
package record

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"

	"github.com/vmkteam/agentkit/fakebin"
	"github.com/vmkteam/agentkit/internal/parse"
)

const (
	root       = "testdata"
	scenarioIn = ".jsonl"
)

// Meta is what a record of a run keeps besides stdout.
type Meta struct {
	Version string   `json:"version"`
	Args    []string `json:"args"`
	Exit    int      `json:"exit"`
	Stderr  string   `json:"stderr,omitempty"` // the tail, as ExitError keeps it
}

// Files are the names of the records of kind, a directory of a release:
// "hook" — PreToolUse-Bash.json, Stop.json, …. An empty kind is the runs:
// the files at the top of a release. None for a kind that is not there.
func Files(fsys fs.FS, kind string) []string {
	_, names := newest(fsys, kind)

	return names
}

// Release is the release the records of kind are of; empty for none.
func Release(fsys fs.FS, kind string) string {
	release, _ := newest(fsys, kind)

	return release
}

// newest is the newest release with records of kind and their names.
func newest(fsys fs.FS, kind string) (string, []string) {
	for _, release := range releases(fsys) {
		names := files(fsys, path.Join(root, release, kind))
		// At the top a release without runs has at most a schema.
		if kind == "" && !slices.ContainsFunc(names, isScenario) {
			continue
		}
		if len(names) > 0 {
			return release, names
		}
	}

	return "", nil
}

// Scenarios are the names of the records of kind that are streams, without
// the extension: "exec-ok".
func Scenarios(fsys fs.FS, kind string) []string {
	var names []string
	for _, name := range Files(fsys, kind) {
		if isScenario(name) {
			names = append(names, strings.TrimSuffix(name, scenarioIn))
		}
	}

	return names
}

// ReadFile reads a record: "hook/Stop.json".
func ReadFile(fsys fs.FS, name string) ([]byte, error) {
	data, _, err := read(fsys, name)

	return data, err
}

// Load reads the record of a run: "exec-ok".
func Load(fsys fs.FS, name string) (fakebin.Record, error) {
	stdout, release, err := read(fsys, name+scenarioIn)
	if err != nil {
		return fakebin.Record{}, err
	}
	data, err := fs.ReadFile(fsys, path.Join(root, release, name+".meta.json"))
	if err != nil {
		return fakebin.Record{}, fmt.Errorf("no meta of %s: %w", name, err)
	}
	var m Meta
	if err := json.Unmarshal(data, &m); err != nil {
		return fakebin.Record{}, fmt.Errorf("meta of %s: %w", name, err)
	}

	return fakebin.Record{Version: release, Name: name, Args: m.Args, Stdout: stdout, Exit: m.Exit, Stderr: m.Stderr}, nil
}

// read reads the file name of the newest release that has it, and tells the
// release.
func read(fsys fs.FS, name string) ([]byte, string, error) {
	for _, release := range releases(fsys) {
		data, err := fs.ReadFile(fsys, path.Join(root, release, name))
		if err == nil {
			return data, release, nil
		}
	}

	return nil, "", fmt.Errorf("no record %q, a name without a release: %w", name, fs.ErrNotExist)
}

// releases are the directories of the releases, the newest first.
func releases(fsys fs.FS) []string {
	entries, _ := fs.ReadDir(fsys, root)
	var out []string
	for _, e := range entries {
		if e.IsDir() {
			out = append(out, e.Name())
		}
	}
	slices.SortFunc(out, func(a, b string) int { return parse.CompareVersions(b, a) })

	return out
}

// files are the names of the files of a directory.
func files(fsys fs.FS, dir string) []string {
	entries, _ := fs.ReadDir(fsys, dir)
	var names []string
	for _, e := range entries {
		if !e.IsDir() {
			names = append(names, e.Name())
		}
	}

	return names
}

func isScenario(name string) bool { return strings.HasSuffix(name, scenarioIn) }
