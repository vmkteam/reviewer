package codex

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/vmkteam/agentkit/internal/file"
	"github.com/vmkteam/agentkit/internal/parse"
	"github.com/vmkteam/agentkit/internal/tomledit"
)

// SystemConfigPath is the config of the machine, below the user's.
const SystemConfigPath = "/etc/codex/config.toml"

// ConfigLayer is a config file Codex reads in a directory.
type ConfigLayer struct {
	Path string
	// Project is the directory holding .codex of a project layer; "" — the
	// config of the user or of the machine.
	Project string
	// Trusted tells a layer Codex applies. A project layer applies in a
	// project the user trusts: the nearest entry of projects in config.toml
	// of the user decides, from the directory of the layer up to the root of
	// its repository, and in a worktree without one — the entry of the main
	// repository. An entry above the root counts for nothing. The config of
	// the user and of the machine is always applied.
	Trusted bool
}

// ConfigLayers are the config files Codex reads in dir, the nearest first:
// .codex/config.toml of dir and of each directory above it up to the root
// of its git repository — of dir alone outside git — then UserConfigPath of
// home and SystemConfigPath. A project file not there is left out. The root
// is where .git is: Codex's project_root_markers set otherwise are not read.
//
// dir is taken as given, as the app-server takes the cwd of a thread: through
// a link into the middle of a repository neither sees what is above the link's
// target. A codex process started there — codex exec, the TUI — goes by the
// real path: for that one, and to have a thread the same, resolve the links
// (filepath.EvalSymlinks) first. So it is for the servers, the trust and the
// root of the hooks too.
func ConfigLayers(dir, home string) ([]ConfigLayer, error) {
	return configLayers(dir, home, SystemConfigPath)
}

// configLayers are ConfigLayers with the config of the machine at system.
func configLayers(dir, home, system string) ([]ConfigLayer, error) {
	sc, err := newScope(dir, home)
	if err != nil {
		return nil, err
	}

	return sc.layers(system), nil
}

// layers are the config files of the directory of the scope. The home
// directory has its .codex/config.toml too, but that is the user's.
func (s scope) layers(system string) []ConfigLayer {
	var layers []ConfigLayer
	for d := s.dir; ; d = filepath.Dir(d) {
		path := ProjectConfigPath(d)
		if exists(path) && !file.Same(path, s.userPath) {
			layers = append(layers, ConfigLayer{Path: path, Project: d, Trusted: s.trust(d) == TrustTrusted})
		}
		if d == s.root || filepath.Dir(d) == d {
			break
		}
	}
	layers = append(layers, ConfigLayer{Path: s.userPath, Trusted: true})
	if exists(system) {
		layers = append(layers, ConfigLayer{Path: system, Trusted: true})
	}

	return layers
}

// appliedConfig is the config of a layer Codex applies, and its path.
type appliedConfig struct {
	*Config
	path string
}

// appliedConfigs are the configs Codex applies in dir, the nearest first:
// those of ConfigLayers it trusts, read.
func appliedConfigs(dir, home, system string) ([]appliedConfig, error) {
	sc, err := newScope(dir, home)
	if err != nil {
		return nil, err
	}
	var out []appliedConfig
	for _, l := range sc.layers(system) {
		c := sc.user
		if l.Path != sc.userPath && l.Trusted {
			if c, err = ReadConfig(l.Path); err != nil {
				return nil, err
			}
		}
		if l.Trusted {
			out = append(out, appliedConfig{Config: c, path: l.Path})
		}
	}

	return out, nil
}

// scope is what the trust of the layers of a directory goes by: dir, the
// root of its repository and, in a worktree, the root of the main one, and
// config.toml of the user with its entries of projects.
type scope struct {
	dir, root, main string
	user            *Config
	userPath        string
	projects        map[string]any
}

func newScope(dir, home string) (scope, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return scope{}, fmt.Errorf("codex: %w", err)
	}
	path := UserConfigPath(home)
	user, err := ReadConfig(path)
	if err != nil {
		return scope{}, err
	}
	projects, _ := user.Value(keyProjects).(map[string]any)
	root, main := projectRoot(dir)

	return scope{dir: dir, root: root, main: main, user: user, userPath: path, projects: projects}, nil
}

// trust is the trust_level of the layer of d: of the nearest entry from d
// up to the root, then of the main repository; "" — none.
func (s scope) trust(d string) string {
	for p := d; ; p = filepath.Dir(p) {
		if level, ok := trustLevel(s.projects, p); ok {
			return level
		}
		if p == s.root || filepath.Dir(p) == p {
			break
		}
	}
	if s.main == "" {
		return ""
	}
	level, _ := trustLevel(s.projects, s.main)

	return level
}

// projectRoot is the root of the repository of dir — dir itself outside git —
// and, in a worktree, the root of its main repository.
func projectRoot(dir string) (root, main string) {
	root, ok := file.GitRoot(dir)
	if !ok {
		return dir, ""
	}
	git := filepath.Join(root, ".git")
	if info, err := os.Stat(git); err == nil && !info.IsDir() {
		main = file.WorktreeMain(git)
	}

	return root, main
}

// trustLevel is the trust_level of the entry of dir in projects, by its path
// as given or as it really is.
func trustLevel(projects map[string]any, dir string) (string, bool) {
	paths := []string{dir}
	if resolved, err := filepath.EvalSymlinks(dir); err == nil && resolved != dir {
		paths = append(paths, resolved)
	}
	for _, p := range paths {
		entry, ok := projects[p].(map[string]any)
		if !ok {
			continue
		}
		if level, ok := entry[keyTrustLevel].(string); ok {
			return level, true
		}
	}

	return "", false
}

// exists tells a file at path, one that cannot be read too; a file in place of
// its directory is none.
func exists(path string) bool {
	_, err := os.Stat(path)

	return err == nil || !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, syscall.ENOTDIR)
}

// EffectiveMCPServer is an MCP server as Codex sees it in a directory, its
// layers merged.
type EffectiveMCPServer struct {
	Name   string
	Config MCPServerConfig
	// Enabled is false for a server a layer turned off with enabled = false.
	Enabled bool
	// Origins are the files the keys of the server come from: url, args,
	// env.A — a table merges key by key, an array is the nearest whole.
	Origins map[string]string
}

// EffectiveMCPServers are the MCP servers of dir as Codex merges them from
// ConfigLayers: key by key, the nearest trusted layer first. They are in the
// order of their names.
func EffectiveMCPServers(dir, home string) ([]EffectiveMCPServer, error) {
	return effectiveMCPServers(dir, home, SystemConfigPath)
}

// effectiveMCPServers are EffectiveMCPServers with the config of the machine
// at system.
func effectiveMCPServers(dir, home, system string) ([]EffectiveMCPServer, error) {
	configs, err := appliedConfigs(dir, home, system)
	if err != nil {
		return nil, err
	}
	merged, origins := map[string]any{}, map[string]string{}
	for _, c := range configs {
		servers, _ := c.Value(mcpServers).(map[string]any)
		merge(merged, servers, c.path, nil, origins)
	}

	out := make([]EffectiveMCPServer, 0, len(merged))
	for _, name := range slices.Sorted(maps.Keys(merged)) {
		m, ok := merged[name].(map[string]any)
		if !ok {
			continue
		}
		s := EffectiveMCPServer{Name: name, Config: mcpServerConfig(m), Enabled: m["enabled"] != false, Origins: map[string]string{}}
		prefix := tomledit.Name([]string{name}) + "."
		for k, path := range origins {
			if key, ok := strings.CutPrefix(k, prefix); ok {
				s.Origins[key] = path
			}
		}
		out = append(out, s)
	}

	return out, nil
}

// merge adds the keys of src that dst lacks — tables key by key — with the
// file of each leaf in origins under its key, as TOML writes it: env."X.Y".
func merge(dst, src map[string]any, path string, prefix []string, origins map[string]string) {
	for k, v := range src {
		key := slices.Concat(prefix, []string{k})
		sub, isTable := v.(map[string]any)
		have, ok := dst[k]
		switch {
		case !ok && isTable:
			t := map[string]any{}
			merge(t, sub, path, key, origins)
			dst[k] = t
		case !ok:
			dst[k], origins[tomledit.Name(key)] = v, path
		case isTable:
			if t, ok := have.(map[string]any); ok {
				merge(t, sub, path, key, origins)
			}
		}
	}
}

// mcpServerConfig reads the keys of MCPServerConfig from a server table; a
// key of another type is left empty.
func mcpServerConfig(m map[string]any) MCPServerConfig {
	var s MCPServerConfig
	for _, f := range s.fields() {
		switch p := f.field.(type) {
		case *string:
			*p, _ = m[f.key].(string)
		case *[]string:
			*p = parse.Strings(m[f.key])
		case *map[string]string:
			*p = parse.StringMap(m[f.key])
		}
	}

	return s
}
