package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"reviewsrv/pkg/reviewer"
	"reviewsrv/pkg/reviewer/ctl"
	"reviewsrv/pkg/reviewer/direct"
	"reviewsrv/pkg/reviewer/runner"

	"github.com/spf13/cobra"
	"github.com/vmkteam/agentkit"
)

var version = "dev"

func main() {
	cfg := &ctl.Config{}
	var multiRaw, judgeRaw string

	rootCmd := &cobra.Command{
		Use:          "reviewctl",
		Short:        "AI code review orchestrator",
		SilenceUsage: true,
		PersistentPreRun: func(cmd *cobra.Command, _ []string) {
			// Skip the banner for `version` so `reviewctl version` stays scriptable.
			if cmd.Name() == "version" {
				return
			}
			slog.Default().InfoContext(cmd.Context(), "reviewctl", "version", version)
		},
	}

	pf := rootCmd.PersistentFlags()
	pf.StringVar(&cfg.Key, "key", os.Getenv(reviewer.EnvProjectKey), "project key (UUID)")
	pf.StringVar(&cfg.URL, "url", os.Getenv("REVIEWSRV_URL"), "reviewsrv server URL (used for API calls from CI)")
	pf.StringVar(&cfg.PublicURL, "public-url", os.Getenv("REVIEWSRV_PUBLIC_URL"), "browser-facing base URL for links in MR comments (defaults to --url)")
	pf.StringVar(&cfg.Runner, "runner", ctl.EnvDefault("REVIEW_RUNNER", runner.RunnerClaude), "runner: claude | opencode | codex | direct (direct = no CLI, calls the API directly)")
	pf.StringVar(&cfg.Model, "model", os.Getenv("REVIEW_MODEL"), "model name (optional; if empty, runner CLI picks its own default)")
	pf.StringVar(&cfg.Dir, "dir", ctl.EnvDefault("REVIEW_DIR", "."), "working directory with review files")
	pf.BoolVar(&cfg.Verbose, "verbose", ctl.EnvBool("REVIEW_VERBOSE", false), "verbose output")
	pf.StringVar(&cfg.GitLabURL, "gitlab-url", os.Getenv("CI_API_V4_URL"), "GitLab API URL")
	pf.StringVar(&cfg.GitLabToken, "gitlab-token", os.Getenv(reviewer.EnvGitLabToken), "GitLab API token")
	pf.StringVar(&cfg.MRIID, "mr-iid", os.Getenv("CI_MERGE_REQUEST_IID"), "MR IID")
	pf.StringVar(&cfg.ProjectID, "project-id", os.Getenv("CI_PROJECT_ID"), "GitLab project ID")
	pf.StringVar(&cfg.SourceBranch, "source-branch", os.Getenv("CI_MERGE_REQUEST_SOURCE_BRANCH_NAME"), "source branch")
	pf.StringVar(&cfg.TargetBranch, "target-branch", os.Getenv("CI_MERGE_REQUEST_TARGET_BRANCH_NAME"), "target branch")
	pf.StringVar(&cfg.Commit, "commit", os.Getenv("CI_COMMIT_SHA"), "commit SHA")
	// CI_COMMIT_AUTHOR ("Name <email>") tracks the actual change author and is
	// stable across pipeline retries, unlike GITLAB_USER_LOGIN which reflects
	// whoever triggered the run. The email is stripped to avoid leaking it
	// into Slack notifications and the public API.
	pf.StringVar(&cfg.Author, "author", ctl.AuthorName(ctl.EnvDefault("CI_COMMIT_AUTHOR", os.Getenv("GITLAB_USER_LOGIN"))), "MR author")
	pf.StringVar(&cfg.MRTitle, "mr-title", os.Getenv("CI_MERGE_REQUEST_TITLE"), "MR title")
	pf.StringVar(&cfg.ExternalID, "external-id", os.Getenv("CI_MERGE_REQUEST_IID"), "external ID")
	pf.StringVar(&cfg.DiffBaseSHA, "diff-base-sha", os.Getenv("CI_MERGE_REQUEST_DIFF_BASE_SHA"), "diff base SHA")
	pf.StringVar(&cfg.SessionID, "session", "", "session ID of the CLI runner to resume (reuses prompt cache); wins over --continue")
	pf.BoolVar(&cfg.ContinueSession, "continue", false, "continue the latest session of the CLI runner in --dir; Codex reports the whole thread, so what it spent earlier is in the review's cost too")
	pf.BoolVar(&cfg.DebugUpload, "debug-upload", ctl.EnvBool("REVIEW_DEBUG_UPLOAD", false), "always upload artifacts to /v1/upload/debug/ (failures upload regardless)")
	pf.BoolVar(&cfg.AllowDangerousPermissions, "allow-dangerous-permissions", ctl.EnvBool("REVIEW_ALLOW_DANGEROUS_PERMISSIONS", true), "pass --auto to opencode, auto-approving permission prompts (default true; required for unattended CI)")
	pf.StringVar(&cfg.CodexSandbox, "codex-sandbox", os.Getenv("REVIEW_CODEX_SANDBOX"), "codex --sandbox mode: workspace-write (default) | read-only | danger-full-access (for containers, where codex's bubblewrap sandbox can't start)")
	pf.StringVar(&cfg.APIProvider, "api-provider", ctl.EnvDefault("REVIEW_API_PROVIDER", "deepseek"), "direct runner provider: deepseek | openai | openai-compat | anthropic (key from ANTHROPIC_API_KEY/OPENAI_API_KEY/DEEPSEEK_API_KEY env)")
	pf.StringVar(&cfg.APIBaseURL, "api-base-url", os.Getenv("REVIEW_API_BASE_URL"), "direct runner API base URL (defaults to provider's standard endpoint)")
	pf.StringVar(&cfg.Effort, "effort", os.Getenv("REVIEW_EFFORT"), "reasoning effort for claude, codex and direct: low|medium|high|xhigh|max (default xhigh)")
	pf.StringVar(&multiRaw, "multi", os.Getenv("REVIEW_MULTI"), "local multi-review panel: comma-separated runner:model members (e.g. codex:gpt-6-sol,opencode:deepseek-v4); bypasses server config, uses ambient credentials")
	pf.StringVar(&judgeRaw, "judge", os.Getenv("REVIEW_JUDGE"), "multi-review judge runner:model (e.g. claude:opus); with >=2 --multi members, fuses them into one review")
	pf.IntVar(&cfg.MaxRounds, "max-rounds", ctl.EnvInt(envMaxRounds, 0), "direct runner round budget (0 = default 60); overrides the runner profile")
	pf.DurationVar(&cfg.Timeout, "timeout", ctl.EnvDuration("REVIEW_TIMEOUT", 30*time.Minute), "timeout of a run: a review, a panel member, the judge (e.g. 30m, 1h); 0 = no timeout")
	// --multi/--judge are local debug overrides (ambient creds, bypass the server
	// panel config). Keep them working but hidden so they don't become a stable CLI
	// contract — production multi-review is driven by the project's runner profiles.
	_ = pf.MarkHidden("multi")
	_ = pf.MarkHidden("judge")

	reviewCmd := &cobra.Command{
		Use:   "review",
		Short: "Full review cycle: prompt → Claude → upload → comment → HTML",
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runReview(cmd, cfg, multiRaw, judgeRaw, slog.Default())
		},
	}

	uploadCmd := &cobra.Command{
		Use:   "upload",
		Short: "Upload local review.json + R*.md to server",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := cfg.Validate("upload"); err != nil {
				return err
			}
			c := ctl.NewController(cfg, nil, slog.Default())
			return c.Upload(cmd.Context())
		},
	}

	commentCmd := &cobra.Command{
		Use:   "comment",
		Short: "Post MR comments for an existing review",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := cfg.Validate("comment"); err != nil {
				return err
			}
			c := ctl.NewController(cfg, nil, slog.Default())
			return c.Comment(cmd.Context())
		},
	}
	commentCmd.Flags().IntVar(&cfg.ReviewID, "review-id", 0, "existing review ID")

	versionCmd := &cobra.Command{
		Use:   "version",
		Short: "Print version",
		RunE: func(cmd *cobra.Command, _ []string) error {
			_, err := cmd.OutOrStdout().Write([]byte("reviewctl " + version + "\n"))
			return err
		},
	}

	rootCmd.AddCommand(reviewCmd, uploadCmd, commentCmd, versionCmd)
	// A cancelled CI job sends SIGTERM: cancel the run context instead of dying
	// mid-flight, so the runner stops and the debug bundle still ships, marked
	// cancelled rather than failed. The runner CLIs sit in process groups of
	// their own, beyond the terminal's signals: a closed terminal (SIGHUP) must
	// stop them the same way.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	// After the first signal, restore the default handling: a second Ctrl+C or
	// SIGTERM ends reviewctl even while it still ships bundles and cleans up.
	context.AfterFunc(ctx, stop)
	err := rootCmd.ExecuteContext(ctx)
	stop()
	if err != nil {
		os.Exit(1)
	}
}

// runReview drives the review subcommand: parse the optional --multi panel, then
// either resolve the server profile and build the primary runner (single review)
// or hand the per-member factory to the controller (multi-review panel, which
// builds one runner per member inside its worktree and bypasses server config).
func runReview(cmd *cobra.Command, cfg *ctl.Config, multiRaw, judgeRaw string, log *slog.Logger) error {
	if err := cfg.Validate("review"); err != nil {
		return err
	}

	multi, err := ctl.ParseMulti(multiRaw)
	if err != nil {
		return err
	}
	cfg.Multi = multi
	if cfg.Judge, err = ctl.ParseJudge(judgeRaw); err != nil {
		return err
	}

	var rr runner.ReviewRunner
	if len(cfg.Multi) == 0 {
		// No local --multi override: fetch server config. applyReviewConfig applies
		// the primary to cfg and, when the project has a judge, populates cfg.Multi
		// (the [primary] + panel members) + cfg.Judge — a server-driven panel.
		if err = applyReviewConfig(cmd, cfg, log); err != nil {
			return err
		}
		if len(cfg.Multi) == 0 { // still single after server config
			if rr, err = buildRunner(cfg, log); err != nil {
				return err
			}
		}
	}

	factory := func(mc *ctl.Config) (runner.ReviewRunner, error) {
		// Members run concurrently: tag each one's runner log lines.
		return buildRunner(mc, log.With("member", mc.Label))
	}
	return ctl.NewController(cfg, rr, log, ctl.WithRunnerFactory(factory)).Review(cmd.Context())
}

// applyReviewConfig fetches the project's resolved panel from the server and
// applies it to cfg. The primary profile fills the single-review runner fields
// (explicit flags still win); when the project configures a judge, the panel
// members ([primary] + additional) and the judge are loaded into cfg so the run
// fans out server-driven. CI needs only the image, project key, server URL and
// credentials.
func applyReviewConfig(cmd *cobra.Command, cfg *ctl.Config, log *slog.Logger) error {
	rc, err := ctl.NewPromptClient(log).FetchConfig(cmd.Context(), cfg.URL, cfg.Key)
	if err != nil {
		return fmt.Errorf("fetch review config: %w", err)
	}

	p := rc.Primary // never nil: the server returns ErrNoRunnerProfile otherwise
	applyProfile(explicitFlags(cmd.Flags().Changed), cfg, p)

	// Task-tracker access: the URL comes from the server config; the CI env var
	// wins over the server-stored token (same precedence as the API keys). The
	// token reaches runners out-of-band — never through the prompt text.
	if rc.Tracker != nil {
		cfg.TrackerURL = rc.Tracker.URL
		cfg.TrackerToken = rc.Tracker.Token
	}
	if v := os.Getenv(envTrackerToken); v != "" {
		cfg.TrackerToken = v
	}

	// A configured judge turns multi-review on: run the full panel ([primary] +
	// additional members), then fuse. No judge → cfg.Multi stays empty → single.
	if rc.Judge != nil {
		cfg.Multi = serverPanelMembers(rc)
		cfg.Judge = profileMember(rc.Judge)
	}

	provider := "" // provider applies to the direct runner only; blank elsewhere
	if cfg.Runner == runner.RunnerDirect {
		provider = cfg.APIProvider
	}
	// The panel members and judge are logged when the panel starts.
	log.InfoContext(cmd.Context(), "applied runner profile",
		"profileId", p.RunnerProfileID, "title", p.Title,
		"runner", cfg.Runner, "model", cfg.Model, "effort", cfg.Effort, "provider", provider, "maxRounds", cfg.MaxRounds)
	return nil
}

// explicitFlags reports a flag as passed when the user gave it on the command
// line — or, for --max-rounds, which CI sets through REVIEW_MAX_ROUNDS, in the
// environment. Other runner settings come from the profile in CI.
func explicitFlags(changed func(string) bool) func(string) bool {
	return func(name string) bool {
		return changed(name) || name == "max-rounds" && os.Getenv(envMaxRounds) != ""
	}
}

// applyProfile fills cfg from the project's primary runner profile. A profile
// value fills a field only when the user didn't pass its flag (changed) and the
// profile has one — explicit flags always win, even an explicit zero.
func applyProfile(changed func(string) bool, cfg *ctl.Config, p *ctl.ResolvedProfile) {
	cfg.RunnerProfileID = p.RunnerProfileID
	cfg.RunnerProfileTitle = p.Title
	cfg.Token = p.Token
	serverDefault(changed, "runner", p.Runner, &cfg.Runner)
	serverDefault(changed, "model", p.Model, &cfg.Model)
	serverDefault(changed, "effort", p.Effort, &cfg.Effort)
	serverDefault(changed, "api-provider", p.APIProvider, &cfg.APIProvider)
	serverDefault(changed, "api-base-url", p.APIBaseURL, &cfg.APIBaseURL)
	if !changed("allow-dangerous-permissions") {
		cfg.AllowDangerousPermissions = p.Params.AllowDangerousPermissions
	}
	cfg.MaxRoundsSet = changed("max-rounds")
	serverDefault(changed, "max-rounds", p.Params.MaxRounds, &cfg.MaxRounds)
}

// serverDefault sets *dst to a profile value unless the flag was passed or the
// profile leaves it unset (zero).
func serverDefault[T comparable](changed func(string) bool, flag string, serverVal T, dst *T) {
	var zero T
	if !changed(flag) && serverVal != zero {
		*dst = serverVal
	}
}

// profileMember wraps a resolved profile as a panel MemberSpec carrying that
// profile, so the member runs with its own credentials/settings and records its
// own snapshot.
func profileMember(p *ctl.ResolvedProfile) *ctl.MemberSpec {
	return &ctl.MemberSpec{Runner: p.Runner, Model: p.Model, Profile: p}
}

// serverPanelMembers builds the full member list for a server-driven panel: the
// primary runner first, then the additional panel members (the [primary] + panel
// run set).
func serverPanelMembers(rc *ctl.ReviewConfig) []ctl.MemberSpec {
	members := make([]ctl.MemberSpec, 0, 1+len(rc.Panel))
	members = append(members, *profileMember(rc.Primary))
	for _, p := range rc.Panel {
		members = append(members, *profileMember(p))
	}
	return members
}

func buildRunner(cfg *ctl.Config, log *slog.Logger) (runner.ReviewRunner, error) {
	cfg.ResolveDefaults()
	switch cfg.Runner {
	case "", runner.RunnerClaude, runner.RunnerOpenCode, runner.RunnerCodex:
		return buildCLIRunner(cfg, log)
	case runner.RunnerDirect:
		return buildDirectRunner(cfg, log)
	default:
		return nil, fmt.Errorf("unknown --runner %q (supported: %s)", cfg.Runner, strings.Join(runner.Names, ", "))
	}
}

// buildCLIRunner builds the runner of a coding agent's CLI. The profile token
// goes to the runner, which injects it per process where the env has none.
func buildCLIRunner(cfg *ctl.Config, log *slog.Logger) (runner.ReviewRunner, error) {
	r := &runner.CLIRunner{
		Harness:         agentkit.Harness(cmp.Or(cfg.Runner, runner.RunnerClaude)),
		Model:           cfg.Model,
		Effort:          cfg.Effort,
		Dir:             cfg.Dir,
		SessionID:       cfg.SessionID,
		ContinueSession: cfg.ContinueSession,
		Token:           cfg.Token,
		TrackerToken:    cfg.TrackerToken,
		Timeout:         cfg.Timeout,
		Log:             log,
	}
	switch r.Harness {
	case agentkit.Codex:
		access, err := codexAccess(cfg.CodexSandbox)
		if err != nil {
			return nil, err
		}
		r.Access = access
	case agentkit.Opencode:
		r.NoAutoApprove = !cfg.AllowDangerousPermissions
		// opencode's effort is a variant of the model, which the model may
		// not have: the runner profile's effort is for the other runners.
		r.Effort = ""
	case agentkit.Claude:
	}
	return r, nil
}

// errCodexSandbox is a --codex-sandbox value reviewctl does not know.
var errCodexSandbox = errors.New("--codex-sandbox: unknown mode")

// codexAccess is the access of a --codex-sandbox mode: empty is workspace-write.
func codexAccess(sandbox string) (agentkit.Access, error) {
	switch sandbox {
	case "", "workspace-write":
		return agentkit.Write, nil
	case "danger-full-access":
		return agentkit.Full, nil
	case "read-only":
		return agentkit.ReadOnly, nil
	}
	return "", fmt.Errorf("%w %q (want workspace-write, danger-full-access or read-only)", errCodexSandbox, sandbox)
}

func buildDirectRunner(cfg *ctl.Config, log *slog.Logger) (runner.ReviewRunner, error) {
	apiKey := directAPIKey(cfg.APIProvider)
	if apiKey == "" {
		apiKey = cfg.Token // runner profile fallback (env still took priority above)
	}
	if apiKey == "" {
		return nil, fmt.Errorf("--runner direct: API key not found in environment (set %s) or runner profile token", strings.Join(directKeyEnvs(cfg.APIProvider), " or "))
	}
	prov, err := direct.NewProvider(direct.ProviderConfig{
		Provider: cfg.APIProvider,
		Model:    cfg.Model,
		BaseURL:  cfg.APIBaseURL,
		APIKey:   apiKey,
	})
	if err != nil {
		return nil, err
	}
	// Tracker access travels as tool config, not prompt text: http_fetch is
	// scoped to the tracker URL and injects the token itself.
	var tracker *direct.TrackerConfig
	if cfg.TrackerURL != "" {
		tracker = &direct.TrackerConfig{URL: cfg.TrackerURL, Token: cfg.TrackerToken}
	}
	return &runner.DirectRunner{
		Provider:    prov,
		Dir:         cfg.Dir,
		DiffBase:    cfg.TargetBranch,
		DiffHead:    cfg.SourceBranch,
		DiffBaseSHA: cfg.DiffBaseSHA,
		Effort:      cfg.Effort,
		MaxRounds:   cfg.MaxRounds,
		CompactAt:   direct.DefaultCompactAt(cfg.APIProvider),
		Tracker:     tracker,
		Timeout:     cfg.Timeout,
		Log:         log,
	}, nil
}

// Env var names that may carry the direct-runner API key, plus the task-tracker
// token override (CI variable wins over the server-stored tracker token; the
// name aliases the canonical reviewer const referenced by assembled prompts).
const (
	envReviewAPIKey    = reviewer.EnvAPIKey
	envMaxRounds       = "REVIEW_MAX_ROUNDS"
	envAnthropicAPIKey = "ANTHROPIC_API_KEY"
	envOpenAIAPIKey    = "OPENAI_API_KEY"
	envDeepSeekAPIKey  = "DEEPSEEK_API_KEY"
	envTrackerToken    = reviewer.EnvTrackerToken
)

// directKeyEnvs reports the env vars that may hold the API key for the given
// provider, in priority order. REVIEW_API_KEY is a provider-agnostic override so
// an arbitrary OpenAI-compatible endpoint need not borrow the DEEPSEEK_API_KEY
// name; the provider-specific name is the fallback. Provider matching is
// case-insensitive, matching direct.NewProvider.
func directKeyEnvs(provider string) []string {
	switch strings.ToLower(strings.TrimSpace(provider)) {
	case "anthropic":
		return []string{envReviewAPIKey, envAnthropicAPIKey}
	case "openai", "openai-compat":
		return []string{envReviewAPIKey, envOpenAIAPIKey}
	default: // deepseek (the default) and any other openai-compatible backend
		return []string{envReviewAPIKey, envDeepSeekAPIKey}
	}
}

func directAPIKey(provider string) string {
	for _, name := range directKeyEnvs(provider) {
		if v := os.Getenv(name); v != "" {
			return v
		}
	}
	return ""
}
