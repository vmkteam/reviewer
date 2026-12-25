package agentkit

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/vmkteam/agentkit/claude"
	"github.com/vmkteam/agentkit/codex"
	"github.com/vmkteam/agentkit/internal/proc"
	"github.com/vmkteam/agentkit/opencode"
)

// LoginStatus is the login of a harness as the harness tells it, in the
// environment a run would have.
type LoginStatus struct {
	Harness  Harness
	LoggedIn bool
	// Method is how, in Claude Code's words: claude.ai, api_key, oauth_token.
	// Codex tells it on a terminal only: its Method is api_key when the key
	// of its environment is the only login, else empty. Empty for opencode.
	Method string
	// Providers are whose APIs the harness can call: Claude Code's one —
	// firstParty, bedrock, vertex; those opencode has a key or a login for.
	// opencode runs its free models with none.
	Providers []string
	// ExpiresAt is when Claude Code's claude.ai login ends; zero is not known.
	ExpiresAt time.Time
}

// Login asks the harness whether it is logged in, through ex — nil is Host{}
// — with env added as Spec.Env is: a key there counts, as it would for a run.
// A harness without a login is no error; one that cannot tell is.
func Login(ctx context.Context, h Harness, ex Executor, env []string) (LoginStatus, error) {
	if ex == nil {
		ex = Host{}
	}

	st := LoginStatus{Harness: h}
	var out proc.Output
	switch h {
	case Claude:
		c := Cmd{Bin: claude.Bin, Args: claude.AuthStatusArgs(), Env: slices.Concat(env, claude.Exec{}.TelemetryEnv())}
		err := lookup(ctx, ex, c, &out, lookupTimeout)
		a, perr := claude.ParseAuthStatus(out.Bytes())
		if perr != nil {
			if err != nil { // how it ended tells more than its output
				perr = fmt.Errorf("%w: %w", err, perr)
			}

			return st, fmt.Errorf("agentkit: claude: the login: %w", perr)
		}
		// Without a login it exits 1, and the JSON is the answer; any other
		// end, or one the JSON does not agree with, is of a check that failed.
		var ee *ExitError
		loggedOut := errors.As(err, &ee) && ee.Code == 1 && !a.LoggedIn && ctx.Err() == nil
		if err != nil && !loggedOut {
			return st, fmt.Errorf("agentkit: claude: the login: %w", err)
		}
		st.LoggedIn, st.Method, st.ExpiresAt = a.LoggedIn, a.Method, a.Expires()
		if a.Provider != "" {
			st.Providers = []string{a.Provider}
		}
	case Codex:
		err := lookup(ctx, ex, Cmd{Bin: codex.Bin, Args: codex.LoginStatusArgs(), Env: env}, &out, lookupTimeout)
		var ee *ExitError
		switch {
		case err == nil:
			st.LoggedIn = true
		case errors.As(err, &ee) && codex.NotLoggedIn(ee.Stderr):
			if lookupEnv(ex, env, codex.KeyEnv) != "" {
				st.LoggedIn, st.Method = true, "api_key"
			}
		default:
			return st, fmt.Errorf("agentkit: codex: the login: %w", err)
		}
	case Opencode:
		if err := lookup(ctx, ex, Cmd{Bin: opencode.Bin, Args: opencode.AuthListArgs(), Env: env}, &out, lookupTimeout); err != nil {
			return st, fmt.Errorf("agentkit: opencode: the login: %w", err)
		}
		ids, err := opencode.ParseAuthList(out.Bytes())
		if err != nil {
			return st, fmt.Errorf("agentkit: %w", err)
		}
		st.LoggedIn, st.Providers = len(ids) > 0, ids
	default:
		return st, fmt.Errorf("agentkit: unknown harness %q", h)
	}

	return st, nil
}
