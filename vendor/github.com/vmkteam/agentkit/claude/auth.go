package claude

import (
	"errors"
	"fmt"
	"time"

	"github.com/vmkteam/agentkit/internal/parse"
)

// AuthStatusArgs are the arguments that print the login of Claude Code as JSON:
// whether there is one, how, and whose API. Without a login it exits 1, the
// JSON printed all the same. The JSON has the e-mail and the organization of
// the account too, which Auth leaves out.
func AuthStatusArgs() []string {
	return []string{"auth", "status", "--json"}
}

// Auth is the login of Claude Code. A key in ANTHROPIC_API_KEY is one too.
type Auth struct {
	LoggedIn bool   `json:"loggedIn"`
	Method   string `json:"authMethod"`  // claude.ai, api_key, oauth_token, none, …
	Provider string `json:"apiProvider"` // whose API: firstParty, bedrock, vertex, foundry
	// ExpiresAt is when a claude.ai login ends, RFC 3339; empty for none.
	ExpiresAt string `json:"loginExpiresAt"`
}

// Expires is ExpiresAt as a time; zero when there is none or it is not one.
func (a Auth) Expires() time.Time {
	t, _ := time.Parse(time.RFC3339, a.ExpiresAt)

	return t
}

// ParseAuthStatus reads the output of AuthStatusArgs. One without a boolean
// loggedIn says nothing of the login and is an error; a null loginExpiresAt
// decodes as none, another field of another type as its zero value.
func ParseAuthStatus(out []byte) (Auth, error) {
	var status struct {
		Auth
		LoggedIn any `json:"loggedIn"` // over that of Auth, to tell false from nothing said
	}
	if err := parse.Read(out, &status); err != nil {
		return Auth{}, fmt.Errorf("claude: the auth status: %w", err)
	}

	loggedIn, ok := status.LoggedIn.(bool)
	if !ok {
		return Auth{}, errors.New("claude: the auth status has no boolean loggedIn")
	}
	status.Auth.LoggedIn = loggedIn

	return status.Auth, nil
}
