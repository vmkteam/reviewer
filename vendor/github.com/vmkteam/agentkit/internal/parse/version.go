package parse

import (
	"cmp"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

var versionRe = regexp.MustCompile(`(?:^|\s)v?(\d+\.\d+\.\d+)\b`)

// Version is the first version in the output of --version of a harness:
// "2.1.358 (Claude Code)", "codex-cli 0.180.0", "opencode v2.5.1".
func Version(out string) (string, error) {
	m := versionRe.FindStringSubmatch(out)
	if m == nil {
		return "", fmt.Errorf("no version in %q", out)
	}

	return m[1], nil
}

// CompareVersions orders dotted versions by their numbers: -1 when a is older
// than b, 0 when they are the same, +1 when a is newer. A part that is not a
// number counts as zero; a missing part counts as zero too, so "2.1" is
// "2.1.0".
func CompareVersions(a, b string) int {
	as, bs := strings.Split(a, "."), strings.Split(b, ".")
	for i := range max(len(as), len(bs)) {
		if c := cmp.Compare(versionPart(as, i), versionPart(bs, i)); c != 0 {
			return c
		}
	}

	return 0
}

func versionPart(parts []string, i int) int {
	if i >= len(parts) {
		return 0
	}
	n, _ := strconv.Atoi(parts[i])

	return n
}
