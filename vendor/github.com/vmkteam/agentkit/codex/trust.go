package codex

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/vmkteam/agentkit/internal/file"
	"github.com/vmkteam/agentkit/internal/jsonobj"
)

// The trust of a project — its trust_level in config.toml of the user — and
// of a hook — HookMetadata.TrustStatus.
const (
	TrustTrusted   = "trusted"   // a project whose .codex Codex loads; a hook it runs
	TrustUntrusted = "untrusted" // a project whose .codex Codex leaves off; a hook no one trusted yet
	TrustModified  = "modified"  // a hook changed since it was trusted, or moved: Codex does not run it
	TrustManaged   = "managed"   // a hook of a managed config: it needs no trust of a person
)

// The keys of config.toml the trust goes under: projects.<path>.trust_level
// and hooks.state.<key of a hook>.trusted_hash. A path and a key of a hook
// hold dots, so an edit names the table and puts them in its value.
const (
	keyProjects    = "projects"
	keyTrustLevel  = "trust_level"
	keyHooksState  = "hooks.state"
	keyTrustedHash = "trusted_hash"
)

// ProjectTrust is the trust_level Codex gives the layer of dir by
// config.toml of home: the nearest entry of projects from dir up to the root
// of its git repository, then, in a worktree, that of its main repository.
// "" — no entry: Codex leaves .codex of dir off, and the TUI asks. A layer
// above dir may still go by another entry: ConfigLayers tells each.
func ProjectTrust(dir, home string) (string, error) {
	sc, err := newScope(dir, home)
	if err != nil {
		return "", err
	}

	return sc.trust(sc.dir), nil
}

// HooksRoot is the directory whose .codex/hooks.json holds the hooks of the
// project of dir: the root of its git repository, or dir itself outside
// git. In a worktree it is the root of the main repository: Codex runs the
// hooks of the main checkout there, not those of the worktree's own, and
// they share their trust. Codex reads hooks.json of each directory from the
// root down to dir as well. The root is looked for from dir as given, its
// links not resolved. A main repository that does not know the worktree is
// not taken: a .git file that came with an archive may name any. In the home
// directory outside git ProjectHooksPath is the user's own hooks file, whose
// hooks run everywhere.
func HooksRoot(dir string) (string, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return "", fmt.Errorf("codex: %w", err)
	}
	root, main := projectRoot(dir)
	if main != "" {
		return main, nil
	}

	return root, nil
}

// ErrProjectUntrusted is a project TrustProject left untrusted: an entry of
// projects nearer to the directory than the root — of a subdirectory, of the
// worktree itself — says so. It is a person's no, and stays: ask the person.
var ErrProjectUntrusted = errors.New("codex: the project is still not trusted")

// TrustProject trusts the project of dir in config.toml of the user of the
// daemon — projects.<real path>.trust_level — and returns the path it
// trusted: HooksRoot of dir, the root of its git repository, of the main
// one in a worktree, as each layer of .codex from there down to dir goes by
// it. Codex loads those layers then, the config and the hooks, each hook
// still to be trusted, and the loaded threads take it at once. Trusting the
// main repository of a worktree trusts all its worktrees. An entry nearer to
// dir decides over the one written: dir still untrusted by it is
// ErrProjectUntrusted, with the path all the same.
//
// To take the trust back, Unset the keys "projects" and the path in the
// Config at UserConfigPath.
func (c *Client) TrustProject(ctx context.Context, dir string) (string, error) {
	root, err := HooksRoot(dir)
	if err != nil {
		return "", err
	}
	path, err := realPath(root)
	if err != nil {
		return "", err
	}
	err = c.configBatchWrite(ctx, keyProjects, map[string]any{path: map[string]any{keyTrustLevel: TrustTrusted}})
	if err != nil {
		return "", err
	}
	level, err := ProjectTrust(dir, c.Info.CodexHome)
	if err != nil {
		return path, err
	}
	if level != TrustTrusted {
		return path, fmt.Errorf("%w: %s: an entry nearer than %s says %q", ErrProjectUntrusted, dir, path, level)
	}

	return path, nil
}

// ErrHooksNotListed is a hook TrustHooks was to trust that Codex does not
// list: the project is not trusted yet — TrustProject goes first — the hooks
// file is not one Codex reads in the directory, it could not read it, or the
// hook there is not as it was written. The warnings of Codex follow it.
var ErrHooksNotListed = errors.New("codex: Codex does not list a hook to trust")

// TrustHooks trusts the hooks of want in the hooks file at path — the one
// the consumer wrote them to, ProjectHooksPath of HooksRoot — as Codex lists
// them for dir, and returns those it trusted: hooks.state.<key>.trusted_hash,
// their hash as they are now, in config.toml of the user of the daemon. A
// hook runs outside the sandbox, so only a hook of that file that is one of
// want — the same event, matcher, command, timeout and status message, and
// nothing else in its entry, as async or onFailure — is trusted, each of want
// once: not a hook that came with the project, nor one of the consumer's a
// commit changed. SetHooks and Write before it put such a one right. A hook
// already trusted counts as one of want. One of want Codex does not list is
// ErrHooksNotListed, and nothing is trusted. A change of a hook or of its
// place makes it modified again. A hook the person turned off stays off,
// trusted or not.
//
// To take the trust back, Unset the keys "hooks", "state" and
// HookMetadata.Key in the Config at UserConfigPath; a hook taken out of its
// file needs none of it.
func (c *Client) TrustHooks(ctx context.Context, dir, path string, want []Hook) ([]HookMetadata, error) {
	out, err := c.UntrustedHooks(ctx, dir, path, want)
	if err != nil || len(out) == 0 {
		return nil, err
	}
	state := make(map[string]any, len(out))
	for _, h := range out {
		state[h.Key] = map[string]any{keyTrustedHash: h.CurrentHash}
	}
	if err := c.configBatchWrite(ctx, keyHooksState, state); err != nil {
		return nil, err
	}

	return out, nil
}

// UntrustedHooks is the hooks of want TrustHooks would trust, and trusts
// none: those of the file at path Codex lists for dir as untrusted or
// modified. None — the hooks of want are all trusted, and run but for one the
// person turned off: HooksList tells it by Enabled. One of want Codex does
// not list is ErrHooksNotListed, as with TrustHooks.
func (c *Client) UntrustedHooks(ctx context.Context, dir, path string, want []Hook) ([]HookMetadata, error) {
	dir, err := realPath(dir) // one not there is an error, and "" is this process's, not the daemon's
	if err != nil {
		return nil, err
	}
	entries, err := c.HooksList(ctx, dir)
	if err != nil {
		return nil, err
	}
	used := make([]bool, len(want))
	var out []HookMetadata
	var said []string // the warnings and errors of Codex
	// hooks/list does not tell all a hook has: onFailure, commandWindows.
	written, err := ReadHooksFile(path)
	if err != nil {
		said = append(said, err.Error())
	}
	for _, e := range entries {
		said = append(said, e.Warnings...)
		for _, he := range e.Errors {
			said = append(said, he.Path+": "+he.Message)
		}
		for _, h := range e.Hooks {
			i := unused(want, used, h)
			if i < 0 || !file.Same(h.SourcePath, path) || err != nil || !written.holdsOnly(want[i]) {
				continue
			}
			used[i] = true
			if h.TrustStatus == TrustUntrusted || h.TrustStatus == TrustModified {
				out = append(out, h)
			}
		}
	}
	if i := slices.Index(used, false); i >= 0 {
		return nil, fmt.Errorf("%w: %s %q in %s; %s", ErrHooksNotListed, want[i].Event, want[i].Command, path, strings.Join(said, "; "))
	}

	return out, nil
}

// unused is the first hook of want not used yet that h is; none — -1.
func unused(want []Hook, used []bool, h HookMetadata) int {
	for i, w := range want {
		if !used[i] && h.is(w) {
			return i
		}
	}

	return -1
}

// is tells the hook w of a hooks file as Codex lists it.
func (h HookMetadata) is(w Hook) bool {
	timeout, err := jsonobj.Seconds(cmp.Or(w.Timeout, DefaultHookTimeout))

	return err == nil && h.EventName == w.Event.appServer() && h.Matcher == w.Matcher && h.Command == w.Command &&
		h.TimeoutSec == timeout && h.StatusMessage == w.StatusMessage && !h.Async
}

// realPath is dir absolute, its links resolved: the path Codex matches an
// entry of projects by in any form of dir.
func realPath(dir string) (string, error) {
	path, err := file.Real(dir)
	if err != nil {
		return "", fmt.Errorf("codex: %w", err)
	}

	return path, nil
}
