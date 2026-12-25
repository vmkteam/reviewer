package main

import (
	"log/slog"
	"slices"
	"testing"

	"reviewsrv/pkg/reviewer/ctl"
	"reviewsrv/pkg/reviewer/runner"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/vmkteam/agentkit"
)

func TestServerPanelMembers(t *testing.T) {
	rc := &ctl.ReviewConfig{
		Primary: &ctl.ResolvedProfile{Runner: "claude", Model: "opus", RunnerProfileID: 1, Token: "tp"},
		Panel: []*ctl.ResolvedProfile{
			{Runner: "codex", Model: "gpt-5.5", RunnerProfileID: 2, Token: "tm"},
			{Runner: "opencode", Model: "deepseek-v4", RunnerProfileID: 3},
		},
		Judge: &ctl.ResolvedProfile{Runner: "claude", Model: "opus", RunnerProfileID: 9, Token: "tj"},
	}

	members := serverPanelMembers(rc)
	require.Len(t, members, 3, "the full run set is [primary] + panel")
	assert.Equal(t, "claude", members[0].Runner)
	require.NotNil(t, members[0].Profile)
	assert.Equal(t, 1, members[0].Profile.RunnerProfileID, "primary is the first member")
	assert.Equal(t, "codex", members[1].Runner)
	assert.Equal(t, "tm", members[1].Profile.Token, "each member carries its own token")
	assert.Equal(t, "opencode", members[2].Runner)

	j := profileMember(rc.Judge)
	assert.Equal(t, "claude", j.Runner)
	assert.Equal(t, "opus", j.Model)
	require.NotNil(t, j.Profile)
	assert.Equal(t, 9, j.Profile.RunnerProfileID)
}

func TestDirectKeyEnvs(t *testing.T) {
	require.Equal(t, []string{"REVIEW_API_KEY", "ANTHROPIC_API_KEY"}, directKeyEnvs("anthropic"))
	require.Equal(t, []string{"REVIEW_API_KEY", "ANTHROPIC_API_KEY"}, directKeyEnvs("Anthropic")) // case-insensitive
	require.Equal(t, []string{"REVIEW_API_KEY", "OPENAI_API_KEY"}, directKeyEnvs("openai-compat"))
	require.Equal(t, []string{"REVIEW_API_KEY", "DEEPSEEK_API_KEY"}, directKeyEnvs("deepseek"))
	require.Equal(t, []string{"REVIEW_API_KEY", "DEEPSEEK_API_KEY"}, directKeyEnvs("")) // default
}

func TestDirectAPIKey(t *testing.T) {
	t.Run("REVIEW_API_KEY overrides any provider", func(t *testing.T) {
		t.Setenv("REVIEW_API_KEY", "universal")
		require.Equal(t, "universal", directAPIKey("openai-compat"))
		require.Equal(t, "universal", directAPIKey("anthropic"))
	})

	t.Run("provider-specific fallback", func(t *testing.T) {
		t.Setenv("REVIEW_API_KEY", "")
		t.Setenv("OPENAI_API_KEY", "oai")
		require.Equal(t, "oai", directAPIKey("openai-compat"))
	})

	t.Run("openai-compat no longer borrows DEEPSEEK_API_KEY", func(t *testing.T) {
		t.Setenv("REVIEW_API_KEY", "")
		t.Setenv("OPENAI_API_KEY", "")
		t.Setenv("DEEPSEEK_API_KEY", "ds")
		require.Empty(t, directAPIKey("openai-compat"))
		require.Equal(t, "ds", directAPIKey("deepseek"))
	})
}

func TestApplyProfile(t *testing.T) {
	p := &ctl.ResolvedProfile{Runner: "direct", Model: "claude-opus-5-5", RunnerProfileID: 5, Title: "direct",
		Params: ctl.RunnerProfileParams{MaxRounds: 120, AllowDangerousPermissions: true}}
	passed := func(flags ...string) func(string) bool {
		return func(name string) bool { return slices.Contains(flags, name) }
	}

	cfg := &ctl.Config{Runner: "claude", MaxRounds: 0}
	applyProfile(passed(), cfg, p)
	assert.Equal(t, "direct", cfg.Runner)
	assert.Equal(t, 120, cfg.MaxRounds, "the profile's budget applies without the flag")
	assert.True(t, cfg.AllowDangerousPermissions)

	cfg = &ctl.Config{Runner: "codex", MaxRounds: 0}
	applyProfile(passed("runner", "max-rounds"), cfg, p)
	assert.Equal(t, "codex", cfg.Runner, "an explicit flag wins")
	assert.Zero(t, cfg.MaxRounds, "an explicit --max-rounds 0 (the default) wins too")
	assert.True(t, cfg.MaxRoundsSet, "and overrides the panel members' profiles")

	cfg = &ctl.Config{MaxRounds: 200}
	applyProfile(passed("max-rounds"), cfg, &ctl.ResolvedProfile{})
	assert.Equal(t, 200, cfg.MaxRounds)
	applyProfile(passed(), cfg, &ctl.ResolvedProfile{})
	assert.Equal(t, 200, cfg.MaxRounds, "a profile without a budget leaves the value alone")

	full := &ctl.ResolvedProfile{Runner: "direct", Model: "m", Effort: "high", APIProvider: "anthropic", APIBaseURL: "https://proxy",
		Params: ctl.RunnerProfileParams{AllowDangerousPermissions: false}}
	cfg = &ctl.Config{Model: "flag-model", AllowDangerousPermissions: true}
	applyProfile(passed("model", "allow-dangerous-permissions"), cfg, full)
	assert.Equal(t, ctl.Config{Runner: "direct", Model: "flag-model", Effort: "high", APIProvider: "anthropic",
		APIBaseURL: "https://proxy", AllowDangerousPermissions: true}, *cfg, "string fields and a passed bool flag")
}

func TestExplicitFlagsCountsMaxRoundsEnv(t *testing.T) {
	none := func(string) bool { return false }
	t.Setenv(envMaxRounds, "")
	assert.False(t, explicitFlags(none)("max-rounds"))

	t.Setenv(envMaxRounds, "200") // how CI sets the budget
	assert.True(t, explicitFlags(none)("max-rounds"))
	assert.False(t, explicitFlags(none)("model"), "other runner settings come from the profile in CI")
}

func TestBuildCLIRunner(t *testing.T) {
	log := slog.New(slog.DiscardHandler)
	build := func(t *testing.T, cfg ctl.Config) *runner.CLIRunner {
		t.Helper()
		rr, err := buildRunner(&cfg, log)
		require.NoError(t, err)
		r, ok := rr.(*runner.CLIRunner)
		require.True(t, ok, "%T", rr)
		return r
	}

	t.Run("no runner is claude", func(t *testing.T) {
		r := build(t, ctl.Config{SessionID: "s", ContinueSession: true, Token: "tok", Effort: "high"})
		assert.Equal(t, agentkit.Claude, r.Harness)
		assert.Equal(t, "s", r.SessionID)
		assert.True(t, r.ContinueSession)
		assert.Equal(t, "tok", r.Token)
		assert.Equal(t, "high", r.Effort)
	})

	t.Run("a codex sandbox is the access", func(t *testing.T) {
		r := build(t, ctl.Config{Runner: runner.RunnerCodex, CodexSandbox: "danger-full-access"})
		assert.Equal(t, agentkit.Full, r.Access)
		_, err := buildRunner(&ctl.Config{Runner: runner.RunnerCodex, CodexSandbox: "all"}, log)
		require.ErrorIs(t, err, errCodexSandbox)
	})

	t.Run("a codex sandbox means nothing to claude", func(t *testing.T) {
		r := build(t, ctl.Config{Runner: runner.RunnerClaude, CodexSandbox: "all"})
		assert.Empty(t, r.Access)
	})

	t.Run("opencode: auto approval only when allowed, no effort", func(t *testing.T) {
		r := build(t, ctl.Config{Runner: runner.RunnerOpenCode, AllowDangerousPermissions: true, Effort: "high"})
		assert.False(t, r.NoAutoApprove)
		assert.Empty(t, r.Effort, "a variant of the model, which it may not have")
		r = build(t, ctl.Config{Runner: runner.RunnerOpenCode, AllowDangerousPermissions: false})
		assert.True(t, r.NoAutoApprove)
	})
}

func TestCodexAccess(t *testing.T) {
	for sandbox, want := range map[string]agentkit.Access{
		"":                   agentkit.Write,
		"workspace-write":    agentkit.Write,
		"danger-full-access": agentkit.Full,
		"read-only":          agentkit.ReadOnly,
	} {
		got, err := codexAccess(sandbox)
		require.NoError(t, err, sandbox)
		assert.Equal(t, want, got, sandbox)
	}
	_, err := codexAccess("--dangerously-bypass-approvals-and-sandbox")
	require.ErrorIs(t, err, errCodexSandbox)
}
