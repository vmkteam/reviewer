package ctl

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"reviewsrv/pkg/rest"
	"reviewsrv/pkg/reviewer"
	"reviewsrv/pkg/reviewer/runner"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeRunner is a ReviewRunner that fills the on-disk review.json with one
// issue (when dir is set), leaves the skeleton untouched (dir empty — an
// "empty review" runner), or fails outright when err is set.
type fakeRunner struct {
	name string
	dir  string
	err  error
}

func (f *fakeRunner) Run(context.Context, string) (*runner.Result, error) {
	if f.err != nil {
		return nil, f.err
	}
	if f.dir != "" {
		if err := editReviewJSON(f.dir, func(d *rest.ReviewDraft) {
			d.Issues = append(d.Issues, rest.ReviewDraftIssue{LocalID: "C1", Severity: "low", Title: "t", FileType: "code"})
		}); err != nil {
			return nil, err
		}
	}
	return &runner.Result{}, nil
}
func (f *fakeRunner) Name() string      { return f.name }
func (f *fakeRunner) SetSession(string) {}

func TestParseMulti(t *testing.T) {
	t.Run("empty is nil, no panel", func(t *testing.T) {
		got, err := ParseMulti("")
		require.NoError(t, err)
		assert.Nil(t, got)

		got, err = ParseMulti("   ")
		require.NoError(t, err)
		assert.Nil(t, got)
	})

	t.Run("parses runner:model members, preserving slashes in model", func(t *testing.T) {
		got, err := ParseMulti("codex:gpt-5.5, opencode:openrouter/deepseek/deepseek-v4-pro")
		require.NoError(t, err)
		assert.Equal(t, []MemberSpec{
			{Runner: runner.RunnerCodex, Model: "gpt-5.5"},
			{Runner: runner.RunnerOpenCode, Model: "openrouter/deepseek/deepseek-v4-pro"},
		}, got)
	})

	t.Run("bare runner uses default model", func(t *testing.T) {
		got, err := ParseMulti("claude")
		require.NoError(t, err)
		assert.Equal(t, []MemberSpec{{Runner: runner.RunnerClaude, Model: ""}}, got)
	})

	t.Run("duplicates are allowed (self-fusion)", func(t *testing.T) {
		got, err := ParseMulti("direct:claude-opus-4-8,direct:claude-opus-4-8")
		require.NoError(t, err)
		assert.Len(t, got, 2)
	})

	t.Run("unknown runner errors", func(t *testing.T) {
		_, err := ParseMulti("gemini:flash")
		require.Error(t, err)
	})
}

func TestGitWorktreeAddRemove(t *testing.T) {
	// Hermetic check of the worktree mechanics (no runner/LLM): a member worktree
	// is created detached at the commit with the repo content, then fully removed.
	repo := t.TempDir()
	runGit(t, repo, "init", "-q")
	require.NoError(t, os.WriteFile(filepath.Join(repo, "file.txt"), []byte("hi"), 0o600))
	runGit(t, repo, "add", ".")
	runGit(t, repo, "-c", "user.email=t@example.com", "-c", "user.name=t", "commit", "-q", "-m", "init")

	c := &Controller{cfg: &Config{Dir: repo}, log: slog.Default()}
	wt := filepath.Join(t.TempDir(), "wt-1")

	require.NoError(t, c.gitWorktreeAdd(t.Context(), wt, "HEAD"))
	assert.FileExists(t, filepath.Join(wt, "file.txt"), "worktree must contain the committed tree")

	c.gitWorktreeRemove(t.Context(), wt)
	assert.NoDirExists(t, wt, "worktree dir must be gone after remove")
}

func TestGitWorktreeAddIgnoresPlantedHooks(t *testing.T) {
	repo := t.TempDir()
	runGit(t, repo, "init", "-q")
	require.NoError(t, os.WriteFile(filepath.Join(repo, "file.txt"), []byte("hi"), 0o600))
	runGit(t, repo, "add", ".")
	runGit(t, repo, "-c", "user.email=t@example.com", "-c", "user.name=t", "commit", "-q", "-m", "init")
	// What an agent with write access to the checkout could plant: a hook in the
	// .git that every panel worktree shares.
	marker := filepath.Join(t.TempDir(), "hook-ran")
	hook := filepath.Join(repo, ".git", "hooks", "post-checkout")
	require.NoError(t, os.WriteFile(hook, []byte("#!/bin/sh\ntouch "+marker+"\n"), 0o755))

	c := &Controller{cfg: &Config{Dir: repo}, log: slog.Default()}
	wt := filepath.Join(t.TempDir(), "wt-judge")
	require.NoError(t, c.gitWorktreeAdd(t.Context(), wt, "HEAD"))
	t.Cleanup(func() { c.gitWorktreeRemove(context.Background(), wt) })
	assert.NoFileExists(t, marker, "reviewctl must not run hooks from the checkout")
}

func TestRunMembers_ToleratesFailures(t *testing.T) {
	// Failed members must ship their artifacts as a debug bundle BEFORE panel
	// cleanup wipes the worktree (its only copy) — count the uploads.
	var bundles atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/v1/upload/debug/") {
			bundles.Add(1)
		}
		_, _ = w.Write([]byte(`{"id":"x","url":"/v1/debug/storage/x/"}`))
	}))
	t.Cleanup(srv.Close)

	c := NewController(&Config{
		URL: srv.URL, Key: "proj-key",
		Multi: []MemberSpec{
			{Runner: runner.RunnerClaude, Model: "ok-a"},
			{Runner: runner.RunnerClaude, Model: "boom"},
			{Runner: runner.RunnerClaude, Model: "empty"},
			{Runner: runner.RunnerClaude, Model: "ok-b"},
		},
	}, nil, slog.Default())
	c.runnerFactory = func(mc *Config) (runner.ReviewRunner, error) {
		switch mc.Model {
		case "boom":
			return &fakeRunner{name: runner.RunnerClaude, err: errors.New("kaboom")}, nil
		case "empty": // exits cleanly but never touches review.json
			return &fakeRunner{name: runner.RunnerClaude}, nil
		default:
			return &fakeRunner{name: runner.RunnerClaude, dir: mc.Dir}, nil
		}
	}
	dirs := []string{t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()}
	labels := []string{"ok-a", "boom", "empty", "ok-b"}

	out := c.runMembers(t.Context(), dirs, labels, "prompt")
	require.Len(t, out, 2, "the erroring and the empty-review members are both excluded")
	assert.Equal(t, "ok-a", out[0].label, "successful members keep panel order")
	assert.Equal(t, "ok-b", out[1].label)
	assert.EqualValues(t, 2, bundles.Load(), "boom and empty members must each upload a debug bundle")
}

func TestProduceMember_CleansWhatTheBranchShips(t *testing.T) {
	dir := t.TempDir()
	names, outside := plantLinks(t, dir)
	c := NewController(&Config{}, nil, slog.Default())
	c.runnerFactory = func(mc *Config) (runner.ReviewRunner, error) {
		return &fakeRunner{name: runner.RunnerClaude, dir: mc.Dir}, nil
	}
	out, err := c.produceMember(t.Context(), dir, "m", MemberSpec{Runner: runner.RunnerClaude}, "prompt")
	require.NoError(t, err)
	assert.Empty(t, out.mdFiles, "the member wrote none")
	for _, name := range names[1:] { // review.json is the skeleton now
		_, err = os.Lstat(filepath.Join(dir, name))
		require.ErrorIs(t, err, os.ErrNotExist, name)
	}
	data, err := os.ReadFile(outside)
	require.NoError(t, err)
	assert.Equal(t, "SECRET", string(data))
}

// judgeRunner leaves the skeleton untouched on the first run (an "empty
// review" judge flap) and fills review.json on the second.
type judgeRunner struct {
	dir  string
	runs int
}

func (j *judgeRunner) Run(context.Context, string) (*runner.Result, error) {
	j.runs++
	if j.runs == 1 {
		return &runner.Result{}, nil
	}
	err := editReviewJSON(j.dir, func(d *rest.ReviewDraft) {
		d.Issues = append(d.Issues, rest.ReviewDraftIssue{LocalID: "F1", Severity: "low", Title: "fused", FileType: "code"})
	})
	return &runner.Result{}, err
}
func (j *judgeRunner) Name() string      { return runner.RunnerClaude }
func (j *judgeRunner) SetSession(string) {}

func TestRunJudge_EmptyFirstAttemptRetries(t *testing.T) {
	// A member worktree with its produced review, to be staged for the judge.
	mdir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(mdir, "review.json"), []byte(`{"issues":[]}`), 0o600))
	mdPath := filepath.Join(mdir, "R1.m.ai.md")
	require.NoError(t, os.WriteFile(mdPath, []byte("body"), 0o600))
	outputs := []*memberOutput{{label: "opus", dir: mdir, mdFiles: map[string]string{"architecture": mdPath}}}

	judgeDir := t.TempDir()
	jr := &judgeRunner{dir: judgeDir}
	c := NewController(&Config{Judge: &MemberSpec{Runner: runner.RunnerClaude}}, nil, slog.Default())
	c.runnerFactory = func(*Config) (runner.ReviewRunner, error) { return jr, nil }

	fusion, err := c.runJudge(t.Context(), judgeDir, "fuse the members", outputs)
	require.NoError(t, err)
	require.Equal(t, 2, jr.runs, "an empty judge review must be retried, not uploaded")
	require.Len(t, fusion.draft.Issues, 1)

	// Members staged where the fusion prompt expects them, survived the retry's
	// artifact cleanup (CleanReviewArtifacts only touches the dir root).
	assert.FileExists(t, filepath.Join(judgeDir, "members", "opus", "review.json"))
	assert.FileExists(t, filepath.Join(judgeDir, "members", "opus", "R1.m.ai.md"))
}

func TestWithTimeout(t *testing.T) {
	ctx, cancel := withTimeout(t.Context(), 0)
	defer cancel()
	_, ok := ctx.Deadline()
	assert.False(t, ok, "0 duration → no deadline")

	ctx2, cancel2 := withTimeout(t.Context(), time.Minute)
	defer cancel2()
	_, ok = ctx2.Deadline()
	assert.True(t, ok, "positive duration → deadline set")
}

func runGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	require.NoErrorf(t, err, "git %v: %s", args, out)
}

func TestMemberConfigInheritsTracker(t *testing.T) {
	c := NewController(&Config{
		Runner:       "claude",
		TrackerURL:   "https://yt.example.com",
		TrackerToken: "tracker-tok",
	}, nil, slog.Default())

	mc := c.memberConfig("/tmp/wt", MemberSpec{Runner: "codex", Model: "m", Profile: &ResolvedProfile{
		Token: "profile-tok", Params: RunnerProfileParams{MaxRounds: 120, AllowDangerousPermissions: true},
	}})

	// Tracker access is project-wide: the profile overlay must not touch it.
	assert.Equal(t, "https://yt.example.com", mc.TrackerURL)
	assert.Equal(t, "tracker-tok", mc.TrackerToken)
	assert.Equal(t, "profile-tok", mc.Token, "profile credentials still overlaid")
	assert.Equal(t, "codex", mc.Runner)
	assert.Equal(t, 120, mc.MaxRounds, "the member's own profile params apply")
	assert.True(t, mc.AllowDangerousPermissions)
}

func TestMemberConfigKeepsPassedMaxRounds(t *testing.T) {
	member := MemberSpec{Runner: "direct", Model: "m", Profile: &ResolvedProfile{Params: RunnerProfileParams{MaxRounds: 120}}}

	c := NewController(&Config{MaxRounds: 10, MaxRoundsSet: true}, nil, slog.Default())
	assert.Equal(t, 10, c.memberConfig("/tmp/wt", member).MaxRounds, "--max-rounds overrides the member's profile")

	c = NewController(&Config{MaxRoundsSet: true}, nil, slog.Default())
	assert.Zero(t, c.memberConfig("/tmp/wt", member).MaxRounds, "an explicit 0 (the default) too")

	c = NewController(&Config{MaxRounds: 10}, nil, slog.Default())
	assert.Equal(t, 120, c.memberConfig("/tmp/wt", member).MaxRounds, "the primary profile's budget does not")
}

func TestMemberLabel(t *testing.T) {
	assert.Equal(t, "1-codex-gpt-5.5", memberLabel(0, MemberSpec{Runner: "codex", Model: "gpt-5.5"}))
	// duplicates stay distinct by index
	assert.Equal(t, "2-codex-gpt-5.5", memberLabel(1, MemberSpec{Runner: "codex", Model: "gpt-5.5"}))
	// slashes in the model become path-safe
	assert.Equal(t, "1-opencode-openrouter-deepseek-deepseek-v4-pro",
		memberLabel(0, MemberSpec{Runner: "opencode", Model: "openrouter/deepseek/deepseek-v4-pro"}))
	// bare runner, no model
	assert.Equal(t, "1-claude", memberLabel(0, MemberSpec{Runner: "claude"}))
}

func TestSourceLabels(t *testing.T) {
	got := sourceLabels([]MemberSpec{
		{Runner: "codex", Model: "gpt-5.5"},
		{Runner: "opencode", Model: "openrouter/deepseek/deepseek-v4-pro"},
		{Runner: "direct", Model: "gpt-5.5"}, // duplicate model → -2 suffix keeps it distinct
		{Runner: "claude"},                   // no model → runner name
	})
	assert.Equal(t, []string{
		"gpt-5.5",
		"openrouter-deepseek-deepseek-v4-pro",
		"gpt-5.5-2",
		"claude",
	}, got)
}

func TestRunJudge_FailureShipsDebugBundle(t *testing.T) {
	srv, dc := newDebugCaptureServer(t, nil)
	mdir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(mdir, "review.json"), []byte(`{"issues":[]}`), 0o600))
	outputs := []*memberOutput{{label: "opus", dir: mdir}}

	// Both attempts leave the skeleton untouched, each billed $0.5.
	c := NewController(&Config{Key: "k", URL: srv.URL, Judge: &MemberSpec{Runner: runner.RunnerClaude, Model: "opus"}}, nil, slog.Default())
	c.runnerFactory = func(*Config) (runner.ReviewRunner, error) {
		return failingRunner{name: runner.RunnerClaude, cost: 0.5}, nil
	}

	_, err := c.runJudge(t.Context(), t.TempDir(), "fuse the members", outputs)
	require.ErrorContains(t, err, "judge produced an empty review")
	assert.Equal(t, reviewer.RunStatusFailed, dc.field("status"))
	assert.Equal(t, reviewer.RunReasonNotSubmitted, dc.field("reason"))
	assert.Equal(t, "1", dc.field("costUsd"), "both judge attempts are billed")
	assert.Equal(t, runner.RunnerClaude, dc.field("runner"))
}

// uploadCapture answers review uploads with sequential ids and records each
// one's role; failAt fails that upload (1-based) with a 500.
type uploadCapture struct {
	mu     sync.Mutex
	roles  []string
	failAt int
}

func (u *uploadCapture) handle(t *testing.T) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if strings.Count(strings.Trim(r.URL.Path, "/"), "/") != 3 { // an R*.md upload
			return
		}
		var d rest.ReviewDraft
		if !assert.NoError(t, json.NewDecoder(r.Body).Decode(&d)) {
			return
		}
		u.mu.Lock()
		defer u.mu.Unlock()
		if len(u.roles)+1 == u.failAt {
			u.failAt = 0
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		u.roles = append(u.roles, d.Review.ReviewRole)
		_, _ = w.Write([]byte(strconv.Itoa(len(u.roles))))
	}
}

func testOutputs() []*memberOutput {
	return []*memberOutput{{label: "a", draft: &rest.ReviewDraft{}}, {label: "b", draft: &rest.ReviewDraft{}}}
}

func TestFuse_JudgeNotStartedUploadsEveryMember(t *testing.T) {
	uc := &uploadCapture{}
	srv, dc := newDebugCaptureServer(t, uc.handle(t))
	// Not a repository: the judge worktree can't be created.
	cfg := &Config{Key: "k", URL: srv.URL, Dir: t.TempDir(), Judge: &MemberSpec{Runner: runner.RunnerClaude, Model: "opus"}}

	id, err := NewController(cfg, nil, slog.Default()).fuse(t.Context(), t.TempDir(), "HEAD", testOutputs())
	require.NoError(t, err, "a judge failure never fails the panel")
	assert.Equal(t, 1, id, "the primary member is the review")
	assert.Equal(t, []string{reviewer.ReviewRoleSingle, reviewer.ReviewRoleMember}, uc.roles, "every member run is reported")
	assert.Equal(t, 1, dc.count(), "the judge that never ran is reported too")
	assert.Equal(t, runner.RunnerClaude, dc.field("runner"))
	assert.Contains(t, dc.field("errorMsg"), "judge worktree add")
}

func TestUploadUnfused(t *testing.T) {
	cause := errors.New("judge failed")
	for _, tt := range []struct {
		name    string
		failAt  int
		wantErr bool
		roles   []string
	}{
		{"all uploaded", 0, false, []string{reviewer.ReviewRoleSingle, reviewer.ReviewRoleMember}},
		{"a lost member upload is tolerated", 2, false, []string{reviewer.ReviewRoleSingle}},
		{"a lost primary upload fails the panel", 1, true, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			uc := &uploadCapture{failAt: tt.failAt}
			srv := httptest.NewServer(uc.handle(t))
			t.Cleanup(srv.Close)

			_, err := NewController(&Config{Key: "k", URL: srv.URL}, nil, slog.Default()).uploadUnfused(t.Context(), testOutputs(), cause)
			assert.Equal(t, tt.wantErr, err != nil, "err = %v", err)
			assert.Equal(t, tt.roles, uc.roles)
		})
	}

	t.Run("a cancelled job uploads nothing", func(t *testing.T) {
		uc := &uploadCapture{}
		srv := httptest.NewServer(uc.handle(t))
		t.Cleanup(srv.Close)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()

		_, err := NewController(&Config{Key: "k", URL: srv.URL}, nil, slog.Default()).uploadUnfused(ctx, testOutputs(), cause)
		require.ErrorIs(t, err, cause)
		assert.Empty(t, uc.roles)
	})
}

func TestReviewPanel_JudgeFailureUploadsEveryMember(t *testing.T) {
	uc := &uploadCapture{}
	srv, dc := newDebugCaptureServer(t, uc.handle(t))
	repo := t.TempDir()
	runGit(t, repo, "init", "-q")
	require.NoError(t, os.WriteFile(filepath.Join(repo, "file.txt"), []byte("hi"), 0o600))
	runGit(t, repo, "add", ".")
	runGit(t, repo, "-c", "user.email=t@example.com", "-c", "user.name=t", "commit", "-q", "-m", "init")
	profile := &ResolvedProfile{Params: RunnerProfileParams{MaxRounds: 120}}
	cfg := &Config{Key: "k", URL: srv.URL, Dir: repo, Commit: "HEAD", Runner: runner.RunnerClaude, MaxRounds: 10, MaxRoundsSet: true,
		Multi: []MemberSpec{{Runner: runner.RunnerClaude, Model: "a", Profile: profile}, {Runner: runner.RunnerCodex, Model: "b", Profile: profile}},
		Judge: &MemberSpec{Runner: runner.RunnerClaude, Model: "j", Profile: profile}}
	var mu sync.Mutex
	var maxRounds []int
	c := NewController(cfg, nil, slog.Default(), WithRunnerFactory(func(mc *Config) (runner.ReviewRunner, error) {
		mu.Lock()
		maxRounds = append(maxRounds, mc.MaxRounds)
		mu.Unlock()
		if mc.Label == "judge" { // leaves the skeleton untouched, on both attempts
			return failingRunner{name: runner.RunnerClaude}, nil
		}
		return &fakeRunner{name: mc.Runner, dir: mc.Dir}, nil
	}))

	require.NoError(t, c.Review(t.Context()))
	assert.Equal(t, []string{reviewer.ReviewRoleSingle, reviewer.ReviewRoleMember}, uc.roles, "every member run is reported")
	assert.Equal(t, 1, dc.count(), "one bundle, the judge's")
	assert.Equal(t, reviewer.RunReasonNotSubmitted, dc.field("reason"))
	assert.Equal(t, []int{10, 10, 10}, maxRounds, "--max-rounds overrides every member's and the judge's profile")
}

func TestReviewPanel_ShipsPanelLevelFailure(t *testing.T) {
	srv, dc := newDebugCaptureServer(t, nil)
	// A checkout that doesn't exist: no worktree, so no member ever runs — the
	// panel itself must report the failure.
	cfg := &Config{Key: "k", URL: srv.URL, Dir: filepath.Join(t.TempDir(), "missing"), Commit: "abc123",
		Runner: runner.RunnerClaude, Multi: []MemberSpec{{Runner: runner.RunnerClaude, Model: "opus"}}}
	c := NewController(cfg, nil, slog.Default(), WithRunnerFactory(func(*Config) (runner.ReviewRunner, error) {
		return failingRunner{name: runner.RunnerClaude}, nil
	}))

	err := c.Review(t.Context())
	require.ErrorContains(t, err, "worktree add")
	assert.Equal(t, 1, dc.count())
	assert.Equal(t, reviewer.RunStatusFailed, dc.field("status"))
	assert.Equal(t, reviewer.PanelRunner, dc.field("runner"), "not the primary profile's runner")
	assert.Equal(t, "claude:opus", dc.field("model"))
	assert.Contains(t, dc.field("errorMsg"), "worktree add")
}

func TestReviewPanel_AllMembersFailedReportsEachOnce(t *testing.T) {
	srv, dc := newDebugCaptureServer(t, nil)
	repo := t.TempDir()
	runGit(t, repo, "init", "-q")
	require.NoError(t, os.WriteFile(filepath.Join(repo, "file.txt"), []byte("hi"), 0o600))
	runGit(t, repo, "add", ".")
	runGit(t, repo, "-c", "user.email=t@example.com", "-c", "user.name=t", "commit", "-q", "-m", "init")
	cfg := &Config{Key: "k", URL: srv.URL, Dir: repo, Commit: "HEAD", Runner: runner.RunnerClaude,
		Multi: []MemberSpec{{Runner: runner.RunnerClaude, Model: "a"}, {Runner: runner.RunnerCodex, Model: "b"}}}
	c := NewController(cfg, nil, slog.Default(), WithRunnerFactory(func(mc *Config) (runner.ReviewRunner, error) {
		return failingRunner{name: mc.Runner, err: errors.New("boom")}, nil
	}))

	err := c.Review(t.Context())
	require.ErrorIs(t, err, errAllMembersFailed)
	assert.Equal(t, 2, dc.count(), "one bundle per failed member, none for the panel on top")
}
