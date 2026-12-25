package claude

import (
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf16"

	"github.com/vmkteam/agentkit/internal/file"
	"github.com/vmkteam/agentkit/internal/proc"
)

// ConfigDirEnv is the variable that moves the directory of Claude Code: its
// settings, sessions, skills and, beside them, .claude.json.
const ConfigDirEnv = "CLAUDE_CONFIG_DIR"

// ErrSessionID is a session id that would not stay a file name.
var ErrSessionID = errors.New("claude: not a session id")

// ConfigDir is where Claude Code of the environment env keeps its settings,
// sessions and skills: CLAUDE_CONFIG_DIR, else .claude in the home directory.
// A nil env is this process's; for a Claude Code run with another — a Host
// with its Env — give that one.
func ConfigDir(env []string) (string, error) {
	dir, err := proc.Dir(env, ConfigDirEnv, ".claude")
	if err != nil {
		return "", fmt.Errorf("claude: the config directory: %w", err)
	}

	return dir, nil
}

// GlobalConfigPath is the file of the user's MCP servers, of the local ones
// by project and of the state of Claude Code: .claude.json in
// CLAUDE_CONFIG_DIR of env, else in the home directory — beside ~/.claude,
// not in it. A nil env is this process's.
func GlobalConfigPath(env []string) (string, error) {
	dir, err := proc.Dir(env, ConfigDirEnv, "")
	if err != nil {
		return "", fmt.Errorf("claude: the global config: %w", err)
	}

	return filepath.Join(dir, ".claude.json"), nil
}

// projectNameMax is how long the name of a project's directory may be before
// Claude Code cuts it and adds a hash of the path.
const projectNameMax = 200

// projectName is the name of the directory of the sessions of dir under
// <config>/projects, as Claude Code 2.1.358 makes it: each UTF-16 unit of the
// path that is not an ASCII letter or digit becomes "-", and a name over 200
// characters is cut to 200 and ends in "-" and the base-36 hash of the whole
// path. dir is taken as it is: Claude Code names the real path, so resolve
// links first, as TranscriptPath does.
func projectName(dir string) string {
	units := utf16.Encode([]rune(dir))
	var b strings.Builder
	b.Grow(len(units))
	for _, u := range units {
		if u < 0x80 && isAlnum(byte(u)) {
			b.WriteByte(byte(u))
		} else {
			b.WriteByte('-')
		}
	}
	name := b.String()
	if len(name) <= projectNameMax {
		return name
	}

	return name[:projectNameMax] + "-" + pathHash(units)
}

func isAlnum(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

// pathHash is the hash Claude Code tells long paths apart by: Java's hash of
// a string over its UTF-16 units, as an int32, its absolute value in base 36.
func pathHash(units []uint16) string {
	var h int32
	for _, u := range units {
		h = 31*h + int32(u)
	}
	v := int64(h)
	if v < 0 {
		v = -v
	}

	return strconv.FormatInt(v, 36)
}

// TranscriptPath is the file Claude Code writes the session to:
// <config>/projects/<the real path of dir as a name>/<session>.jsonl. dir is
// where the session started — CLAUDE_PROJECT_DIR, the project_dir of the
// statusline — not the cwd of a hook, which follows the model's cd. It must
// exist: its links are resolved.
func TranscriptPath(config, dir, session string) (string, error) {
	if session == "" || session == "." || session == ".." || strings.ContainsAny(session, `/\`) {
		return "", fmt.Errorf("%w: %q", ErrSessionID, session)
	}
	resolved, err := realDir(dir)
	if err != nil {
		return "", err
	}

	return filepath.Join(config, "projects", projectName(resolved), session+".jsonl"), nil
}

// realDir is dir absolute with its links resolved: /tmp is /private/tmp on
// macOS, and Claude Code names the latter.
func realDir(dir string) (string, error) {
	resolved, err := file.Real(dir)
	if err != nil {
		return "", fmt.Errorf("claude: %w", err)
	}

	return resolved, nil
}

// SkillDir is the directory of a project's skills, one subdirectory each.
func SkillDir(project string) string {
	return filepath.Join(project, ".claude", "skills")
}

// UserSkillDir is the directory of the user's skills under the config
// directory.
func UserSkillDir(config string) string {
	return filepath.Join(config, "skills")
}
