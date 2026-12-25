package opencode

import (
	"fmt"

	"github.com/vmkteam/agentkit/internal/parse"
)

// AuthListArgs are the arguments that print, as JSON, the providers opencode has
// a key or a login for: of its store and of the environment. A private
// server, as Exec runs: the background service would tell its own
// environment.
func AuthListArgs() []string {
	return []string{"auth", "list", "--format", "json", standalone}
}

// ParseAuthList reads the ids of the providers out of the output of AuthListArgs;
// a provider whose id is not a string is left out.
func ParseAuthList(out []byte) ([]string, error) {
	var providers []struct {
		ID string `json:"id"`
	}
	if err := parse.Read(out, &providers); err != nil {
		return nil, fmt.Errorf("opencode: the auth list: %w", err)
	}
	ids := make([]string, 0, len(providers))
	for _, p := range providers {
		if p.ID != "" {
			ids = append(ids, p.ID)
		}
	}

	return ids, nil
}
