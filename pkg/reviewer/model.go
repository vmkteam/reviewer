package reviewer

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"reviewsrv/pkg/db"

	"github.com/go-pg/pg/v10"
)

const (
	ReviewTypeArchitecture = "architecture"
	ReviewTypeCode         = "code"
	ReviewTypeSecurity     = "security"
	ReviewTypeTests        = "tests"
	ReviewTypeOperability  = "operability"

	SeverityCritical = "critical"
	SeverityHigh     = "high"
	SeverityMedium   = "medium"
	SeverityLow      = "low"

	TrafficLightRed    = "red"
	TrafficLightYellow = "yellow"
	TrafficLightGreen  = "green"

	// Verdict labels of a processed issue (issues.statusId 4, 5, 6) as the
	// project-instructions export names them.
	VerdictValid         = "Valid"
	VerdictFalsePositive = "False positive"
	VerdictIgnored       = "Ignored"

	// Review roles (reviews.reviewRole): a standalone review, a panel member of
	// a fusion, or the fusion/synthesis itself. See docs/llm/MultiReview.md.
	ReviewRoleSingle = "single"
	ReviewRoleMember = "member"
	ReviewRoleFusion = "fusion"
)

var (
	ReviewTypes            = []string{ReviewTypeArchitecture, ReviewTypeCode, ReviewTypeSecurity, ReviewTypeTests, ReviewTypeOperability}
	Severities             = []string{SeverityCritical, SeverityHigh, SeverityMedium, SeverityLow}
	ReviewRoles            = []string{ReviewRoleSingle, ReviewRoleMember, ReviewRoleFusion}
	ErrInvalidReviewType   = errors.New("invalid review type")
	ErrDuplicateReviewType = errors.New("duplicate review type")
	ErrReviewNotFound      = errors.New("review not found")
	ErrProjectNotFound     = errors.New("project not found")
)

// IsValidReviewType checks if the given review type is supported.
func IsValidReviewType(rt string) bool {
	return slices.Contains(ReviewTypes, rt)
}

// IsValidSeverity checks if the given severity is supported.
func IsValidSeverity(s string) bool {
	return slices.Contains(Severities, s)
}

// IsValidReviewRole checks if the given review role is supported.
func IsValidReviewRole(r string) bool {
	return slices.Contains(ReviewRoles, r)
}

type Review struct {
	db.Review
	ReviewFiles         ReviewFiles
	LastVersionReviewID *int
}

// NewReview converts a db.Review to the domain model, returning nil for nil input.
func NewReview(in *db.Review) *Review {
	if in == nil {
		return nil
	}

	return &Review{
		Review: *in,
	}
}

type ReviewFile struct {
	db.ReviewFile
	Issues Issues
}

// NewReviewFile converts a db.ReviewFile to the domain model, returning nil for nil input.
func NewReviewFile(in *db.ReviewFile) *ReviewFile {
	if in == nil {
		return nil
	}

	return &ReviewFile{
		ReviewFile: *in,
	}
}

type Issue struct {
	db.Issue
}

// NewIssue converts a db.Issue to the domain model, returning nil for nil input.
// Deduplicates Content when it matches Description (common in LLM-generated issues).
func NewIssue(in *db.Issue) *Issue {
	if in == nil {
		return nil
	}

	out := &Issue{Issue: *in}
	if out.Content == out.Description {
		out.Content = ""
	}
	return out
}

// IsValid reports whether the team marked the issue Valid.
func (i *Issue) IsValid() bool {
	return i.StatusID == db.StatusValid
}

// Verdict returns the team's verdict label of the issue, empty while the issue
// is unprocessed.
func (i *Issue) Verdict() string {
	switch i.StatusID {
	case db.StatusValid:
		return VerdictValid
	case db.StatusFalsePositive:
		return VerdictFalsePositive
	case db.StatusIgnored:
		return VerdictIgnored
	}
	return ""
}

type Project struct {
	db.Project
}

// NewProject converts a db.Project to the domain model, returning nil for nil input.
func NewProject(in *db.Project) *Project {
	if in == nil {
		return nil
	}

	return &Project{
		Project: *in,
	}
}

// HasSlackWebhook returns true if the project has a configured Slack webhook.
func (p *Project) HasSlackWebhook() bool {
	return p.SlackChannel != nil && p.SlackChannel.WebhookURL != ""
}

// MergeRequestLink returns the VCS URL and label ("MR !42" on GitLab, "PR #42" on
// GitHub) of the merge request with the given external ID. Both are empty unless
// externalID is a positive MR number and the project has a VCS URL.
func (p *Project) MergeRequestLink(externalID string) (url, label string) {
	iid, err := strconv.Atoi(externalID)
	if err != nil || iid <= 0 || p.VcsURL == "" {
		return "", ""
	}

	base := strings.TrimRight(p.VcsURL, "/")
	if strings.Contains(base, "github.com") {
		return fmt.Sprintf("%s/pull/%d", base, iid), fmt.Sprintf("PR #%d", iid)
	}

	return fmt.Sprintf("%s/-/merge_requests/%d", base, iid), fmt.Sprintf("MR !%d", iid)
}

type TaskTracker struct {
	db.TaskTracker
}

// NewTaskTracker converts a db.TaskTracker to the domain model, returning nil for nil input.
func NewTaskTracker(in *db.TaskTracker) *TaskTracker {
	if in == nil {
		return nil
	}

	return &TaskTracker{
		TaskTracker: *in,
	}
}

type RunnerProfile struct {
	db.RunnerProfile
}

// NewRunnerProfile converts a db.RunnerProfile to the domain model, returning nil for nil input.
func NewRunnerProfile(in *db.RunnerProfile) *RunnerProfile {
	if in == nil {
		return nil
	}

	return &RunnerProfile{
		RunnerProfile: *in,
	}
}

type Prompt struct {
	db.Prompt
}

// NewPrompt converts a db.Prompt to the domain model, returning nil for nil input.
func NewPrompt(in *db.Prompt) *Prompt {
	if in == nil {
		return nil
	}

	return &Prompt{
		Prompt: *in,
	}
}

type IssueStats db.ReviewFileIssueStats

// Add accumulates severity counters from another IssueStats.
func (s *IssueStats) Add(other IssueStats) {
	s.Critical += other.Critical
	s.High += other.High
	s.Medium += other.Medium
	s.Low += other.Low
	s.Total += other.Total
}

func calcIssueStats(issues Issues) IssueStats {
	var s IssueStats
	for _, iss := range issues {
		switch iss.Severity {
		case SeverityCritical:
			s.Critical++
		case SeverityHigh:
			s.High++
		case SeverityMedium:
			s.Medium++
		case SeverityLow:
			s.Low++
		}
	}
	s.Total = s.Critical + s.High + s.Medium + s.Low
	return s
}

// CalcTrafficLight returns "red", "yellow", or "green" based on issue severity counts.
func CalcTrafficLight(s IssueStats) string {
	return calcTrafficLight(s)
}

func calcTrafficLight(s IssueStats) string {
	switch {
	case s.Critical >= 1 || s.High >= 2:
		return TrafficLightRed
	case s.High >= 1 || s.Medium >= 3:
		return TrafficLightYellow
	default:
		return TrafficLightGreen
	}
}

// ProjectStats contains aggregated review stats per project.
type ProjectStats struct {
	ProjectID    int       `pg:"projectId"`
	ReviewCount  int       `pg:"reviewCount"`
	CreatedAt    time.Time `pg:"createdAt"`
	Author       string    `pg:"author"`
	TrafficLight string    `pg:"trafficLight"`
}

// ReviewSearch contains search params for listing reviews.
type ReviewSearch struct {
	ProjectID    int
	Title        *string
	Author       *string
	TrafficLight *string
	ExternalID   *string
	FromReviewID *int
	// ParentReviewID, when set, lists a fusion review's panel members (children).
	ParentReviewID *int
	// IncludeMembers keeps reviewRole='member' rows in the result. Default false:
	// members are link-only and filtered from lists/aggregations (the fusion is
	// primary). A ParentReviewID query implies members, so the exclusion is also
	// skipped when ParentReviewID is set.
	IncludeMembers bool
}

// ToDB converts domain search params to the database layer representation.
func (s *ReviewSearch) ToDB() *db.ReviewSearch {
	if s == nil {
		return nil
	}

	search := &db.ReviewSearch{
		ProjectID:      &s.ProjectID,
		TitleILike:     s.Title,
		AuthorILike:    s.Author,
		TrafficLight:   s.TrafficLight,
		ExternalID:     s.ExternalID,
		IDLt:           s.FromReviewID,
		ParentReviewID: s.ParentReviewID,
	}
	// Members are link-only: exclude them from default lists so the fusion review
	// is the primary one. A by-id read (ReviewByID) bypasses this search, so a
	// member stays reachable by direct URL; a ParentReviewID query wants members.
	if !s.IncludeMembers && s.ParentReviewID == nil {
		search.With("?.? <> ?", pg.Ident("t"), pg.Ident(db.Columns.Review.ReviewRole), ReviewRoleMember)
	}
	return search
}

// IssueSearch contains search params for listing issues.
type IssueSearch struct {
	ReviewID        int
	ProjectID       *int
	StatusIDs       []int
	FromIssueID     *int
	Severity        *string
	IssueType       *string
	ReviewType      *string
	ExcludeArchived bool
	// ValidProcessedAfter keeps only the Valid issues whose verdict was set
	// after the given moment; issues with other statuses are not affected.
	ValidProcessedAfter *time.Time
}

// ToDB converts domain search params to the database layer representation.
func (s *IssueSearch) ToDB() *db.IssueSearch {
	if s == nil {
		return nil
	}

	search := &db.IssueSearch{
		Severity:             s.Severity,
		IssueType:            s.IssueType,
		ReviewFileReviewType: s.ReviewType,
		StatusIDs:            s.StatusIDs,
		ReviewProjectID:      s.ProjectID,
	}
	if s.ReviewID != 0 {
		search.ReviewID = &s.ReviewID
	}
	if s.FromIssueID != nil {
		search.With("?.? > ?", pg.Ident("t"), pg.Ident(db.Columns.Issue.ID), *s.FromIssueID)
	}
	if s.ExcludeArchived {
		t := true
		search.ArchivedAtIsNull = &t
	}
	if s.ValidProcessedAfter != nil {
		search.With("(?.? <> ? OR ?.? > ?)",
			pg.Ident("t"), pg.Ident(db.Columns.Issue.StatusID), db.StatusValid,
			pg.Ident("t"), pg.Ident(db.Columns.Issue.ProcessedAt), *s.ValidProcessedAfter)
	}
	return search
}

type SlackChannel struct {
	db.SlackChannel
}

// NewSlackChannel converts a db.SlackChannel to the domain model, returning nil for nil input.
func NewSlackChannel(in *db.SlackChannel) *SlackChannel {
	if in == nil {
		return nil
	}

	return &SlackChannel{
		SlackChannel: *in,
	}
}
