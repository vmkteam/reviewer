package ctl

import (
	"testing"

	"reviewsrv/pkg/reviewer/runner"

	"github.com/stretchr/testify/assert"
)

func TestConfigValidate(t *testing.T) {
	tests := []struct {
		name    string
		cfg     Config
		cmd     string
		wantErr bool
	}{
		{"empty key", Config{URL: "http://x"}, "review", true},
		{"empty url", Config{Key: "k"}, "review", true},
		{"valid review", Config{Key: "k", URL: "http://x"}, "review", false},
		{"valid upload", Config{Key: "k", URL: "http://x"}, "upload", false},
		{"comment no id", Config{Key: "k", URL: "http://x"}, "comment", true},
		{"comment with id", Config{Key: "k", URL: "http://x", ReviewID: 1}, "comment", false},
		{"max rounds default", Config{Key: "k", URL: "http://x", MaxRounds: 0}, "review", false},
		{"max rounds in bounds", Config{Key: "k", URL: "http://x", MaxRounds: 120}, "review", false},
		{"max rounds too low", Config{Key: "k", URL: "http://x", MaxRounds: 3}, "review", true},
		{"max rounds too high", Config{Key: "k", URL: "http://x", MaxRounds: 10000}, "review", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.cfg.Validate(tt.cmd)
			if tt.wantErr {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

func TestConfigResolveDefaults(t *testing.T) {
	tests := []struct {
		name       string
		runner     string
		provider   string
		model      string
		effort     string
		wantModel  string
		wantEffort string
	}{
		{"claude defaults to opus on xhigh", runner.RunnerClaude, "", "", "", "opus", "xhigh"},
		{"empty runner defaults to claude", "", "", "", "", "opus", "xhigh"},
		{"claude with explicit model preserved", runner.RunnerClaude, "", "sonnet", "", "sonnet", "xhigh"},
		{"claude effort preserved", runner.RunnerClaude, "", "", "high", "opus", "high"},
		{"opencode empty model stays empty", runner.RunnerOpenCode, "", "", "", "", ""},
		{"opencode explicit model preserved", runner.RunnerOpenCode, "", "anthropic/claude-opus-4", "", "anthropic/claude-opus-4", ""},
		{"direct+anthropic pins a model", runner.RunnerDirect, "anthropic", "", "", "claude-opus-5-6", "xhigh"},
		{"direct+anthropic explicit model and effort preserved", runner.RunnerDirect, "anthropic", "claude-opus-5-5", "max", "claude-opus-5-5", "max"},
		{"direct+openai has no default model", runner.RunnerDirect, "openai", "", "", "", "xhigh"},
		{"direct+deepseek has no default model", runner.RunnerDirect, "deepseek", "", "", "", "xhigh"},
		{"direct+openai-compat gets no effort", runner.RunnerDirect, "openai-compat", "m", "", "m", ""},
		{"codex pins a default model", runner.RunnerCodex, "", "", "", "gpt-6.3-astra", "xhigh"},
		{"codex explicit model preserved", runner.RunnerCodex, "", "gpt-5.5", "", "gpt-5.5", "xhigh"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := Config{Runner: tt.runner, APIProvider: tt.provider, Model: tt.model, Effort: tt.effort}
			c.ResolveDefaults()
			assert.Equal(t, tt.wantModel, c.Model)
			assert.Equal(t, tt.wantEffort, c.Effort)
		})
	}
}

func TestConfigDefaultEffortIsWhatTheProviderSends(t *testing.T) {
	c := Config{Runner: runner.RunnerDirect, APIProvider: "openai", APIBaseURL: "https://llm.example.com/v1", Model: "m"}
	c.ResolveDefaults()
	assert.Empty(t, c.Effort, "OpenAI behind a proxy gets none")

	c = Config{Runner: runner.RunnerDirect, APIProvider: "Anthropic"}
	c.ResolveDefaults()
	assert.Equal(t, "claude-opus-5-6", c.Model, "a provider's name is case-insensitive, as in direct.NewProvider")
}

func TestConfigHasGitLab(t *testing.T) {
	tests := []struct {
		name string
		cfg  Config
		want bool
	}{
		{"all set", Config{GitLabToken: "t", GitLabURL: "u", MRIID: "1", ProjectID: "2"}, true},
		{"no token", Config{GitLabURL: "u", MRIID: "1", ProjectID: "2"}, false},
		{"no url", Config{GitLabToken: "t", MRIID: "1", ProjectID: "2"}, false},
		{"no mriid", Config{GitLabToken: "t", GitLabURL: "u", ProjectID: "2"}, false},
		{"no project", Config{GitLabToken: "t", GitLabURL: "u", MRIID: "1"}, false},
		{"empty", Config{}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, tt.cfg.HasGitLab())
		})
	}
}
