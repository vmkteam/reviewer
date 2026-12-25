package codex

import (
	"fmt"

	"github.com/vmkteam/agentkit/internal/file"
	"github.com/vmkteam/agentkit/internal/parse"
)

// The instruction files Codex looks for in a directory before the names of
// project_doc_fallback_filenames: the first one there is read (0.179,
// checked live).
const (
	InstructionOverride = "AGENTS.override.md"
	InstructionFile     = "AGENTS.md"
)

const (
	keyDocFallback = "project_doc_fallback_filenames"
	keyDocMaxBytes = "project_doc_max_bytes"
)

// InstructionFiles are the instruction files of the project Codex reads in
// dir, the root first: of each directory from the root of its repository —
// dir alone outside git — down to dir, the first one there of
// InstructionOverride, InstructionFile and the names of
// project_doc_fallback_filenames, in this order. The keys are of the nearest
// trusted layer of ConfigLayers that has them, without the -c and the
// profile of a run; project_doc_max_bytes = 0 reads none, and a small one
// has Codex cut the files short — the list does not know. The instructions of
// the user, AGENTS.md of home, are not among them.
//
// Links in dir are resolved, as in the working directory of a codex process. A
// thread of the app-server whose cwd is a link goes by the path as given,
// instructions included: see ConfigLayers.
func InstructionFiles(dir, home string) ([]string, error) {
	return instructionFiles(dir, home, SystemConfigPath)
}

// instructionFiles are InstructionFiles with the config of the machine at
// system.
func instructionFiles(dir, home, system string) ([]string, error) {
	// Before the config is read: its layers and the files are of one path.
	wd, err := file.Real(dir)
	if err != nil {
		return nil, fmt.Errorf("codex: %w", err)
	}
	configs, err := appliedConfigs(wd, home, system)
	if err != nil {
		return nil, err
	}
	var fallback, maxBytes any
	for _, c := range configs {
		if fallback == nil {
			fallback = c.Value(keyDocFallback)
		}
		if maxBytes == nil {
			maxBytes = c.Value(keyDocMaxBytes)
		}
	}
	if maxBytes == int64(0) {
		return nil, nil
	}
	root, _ := projectRoot(wd)

	return file.FirstOf(wd, root, append([]string{InstructionOverride, InstructionFile}, parse.Strings(fallback)...)), nil
}
