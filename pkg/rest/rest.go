package rest

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"reviewsrv/pkg/db"
	"reviewsrv/pkg/reviewer"
	"reviewsrv/pkg/slack"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"
)

type Handler struct {
	pm       *reviewer.ProjectManager
	rm       *reviewer.ReviewManager
	notifier *slack.Notifier
	metrics  *reviewer.RunMetrics
	baseURL  string
}

// NewHandler creates a REST handler with review management and Slack
// notifications. metrics counts completed runs (nil = off).
func NewHandler(dbc db.DB, notifier *slack.Notifier, baseURL string, metrics *reviewer.RunMetrics) *Handler {
	return &Handler{
		pm:       reviewer.NewProjectManager(dbc),
		rm:       reviewer.NewReviewManager(dbc),
		notifier: notifier,
		metrics:  metrics,
		baseURL:  baseURL,
	}
}

func (h *Handler) projectByKey(c echo.Context) (*reviewer.Project, error) {
	projectKey := c.Param("projectKey")
	if _, err := uuid.Parse(projectKey); err != nil {
		return nil, echo.NewHTTPError(http.StatusBadRequest, "invalid project key")
	}

	project, err := h.pm.GetByKey(c.Request().Context(), projectKey)
	if err != nil {
		return nil, echo.NewHTTPError(http.StatusInternalServerError, err.Error())
	}
	if project == nil {
		return nil, echo.NewHTTPError(http.StatusNotFound, "project key not found")
	}

	return project, nil
}

// CreateReview accepts a review draft via JSON, persists it, and sends a Slack notification.
func (h *Handler) CreateReview(c echo.Context) error {
	project, err := h.projectByKey(c)
	if err != nil {
		return err
	}

	var draft ReviewDraft
	if err = c.Bind(&draft); err != nil {
		return err
	}

	if err = draft.Validate(); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, err.Error())
	}

	// A fusion upload carries memberReviewIds; the review and the child links are
	// persisted in one transaction so a bad/foreign member id rolls the fusion back
	// instead of leaving it with half-linked members. Empty for single/member uploads.
	model := draft.ToModel()
	rv, err := h.rm.CreateReviewWithMembers(c.Request().Context(), project, &model, draft.Review.MemberReviewIDs)
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, err.Error())
	}

	h.notifySlack(project, rv)
	// A run that got its review uploaded completed; the others arrive as debug bundles.
	meta := draft.Review
	h.metrics.Observe(project.Title, cmp.Or(meta.RunnerProfile.Runner, meta.ModelInfo.Runner), reviewer.RunStatusOK, "", meta.ModelInfo.CostUsd)

	return c.String(http.StatusOK, strconv.Itoa(rv.ID))
}

// notifySlack announces a review. A member review is link-only, hidden from
// the lists: its fusion (or the promoted single review) is announced instead.
func (h *Handler) notifySlack(project *reviewer.Project, rv *reviewer.Review) {
	if h.notifier == nil || !project.HasSlackWebhook() || rv.ReviewRole == reviewer.ReviewRoleMember {
		return
	}

	var stats slack.IssueStats
	for _, rf := range rv.ReviewFiles {
		stats.Critical += rf.IssueStats.Critical
		stats.High += rf.IssueStats.High
		stats.Medium += rf.IssueStats.Medium
		stats.Low += rf.IssueStats.Low
	}

	mrURL, mrLabel := project.MergeRequestLink(rv.ExternalID)
	notif := slack.ReviewNotification{
		WebhookURL:   project.SlackChannel.WebhookURL,
		ProjectTitle: project.Title,
		ReviewID:     rv.ID,
		Title:        rv.Title,
		Author:       rv.Author,
		SourceBranch: rv.SourceBranch,
		TargetBranch: rv.TargetBranch,
		TrafficLight: rv.TrafficLight,
		IssueStats:   stats,
		ReviewURL:    fmt.Sprintf("%s/reviews/%d/", h.baseURL, rv.ID),
		MRURL:        mrURL,
		MRLabel:      mrLabel,
	}

	go h.notifier.Send(context.Background(), notif)
}

// UploadReviewFile replaces the content of an existing review file from the request body.
func (h *Handler) UploadReviewFile(c echo.Context) error {
	project, err := h.projectByKey(c)
	if err != nil {
		return err
	}

	reviewID, err := strconv.Atoi(c.Param("reviewId"))
	if err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "invalid reviewId")
	}

	reviewType := c.Param("reviewType")
	rf, err := h.rm.ReviewFileByKey(c.Request().Context(), reviewID, reviewType, project.ID)
	if err != nil {
		if errors.Is(err, reviewer.ErrInvalidReviewType) {
			return echo.NewHTTPError(http.StatusBadRequest, err.Error())
		}
		return echo.NewHTTPError(http.StatusInternalServerError, err.Error())
	}
	if rf == nil {
		return echo.NewHTTPError(http.StatusNotFound, "review file not found")
	}

	content, err := io.ReadAll(c.Request().Body)
	if err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, err.Error())
	}

	if _, err := h.rm.UpdateReviewFileContent(c.Request().Context(), rf, string(content)); err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, err.Error())
	}

	return c.NoContent(http.StatusOK)
}

// ReviewFixMarkdown returns a markdown document listing valid issues of a review,
// intended to be consumed by Claude Code as a fix task prompt.
// URL contract: /v1/rpc/review-fix-<id>.md — .md suffix is required.
func (h *Handler) ReviewFixMarkdown(c echo.Context) error {
	param := c.Param("id")
	if !strings.HasSuffix(param, ".md") {
		return echo.NewHTTPError(http.StatusBadRequest, "invalid review id")
	}
	reviewID, err := strconv.Atoi(strings.TrimSuffix(param, ".md"))
	if err != nil || reviewID <= 0 {
		return echo.NewHTTPError(http.StatusBadRequest, "invalid review id")
	}

	md, err := h.rm.RenderFixMarkdown(c.Request().Context(), h.pm, reviewID)
	if err != nil {
		if errors.Is(err, reviewer.ErrReviewNotFound) {
			return echo.NewHTTPError(http.StatusNotFound, "review not found")
		}
		return echo.NewHTTPError(http.StatusInternalServerError, err.Error())
	}

	return c.Blob(http.StatusOK, "text/markdown; charset=utf-8", []byte(md))
}

// ProjectInstructionsMarkdown returns a markdown document with the project's
// current instructions and its issues with a team verdict (Valid, False
// positive, Ignored), intended to be consumed by an LLM that updates
// project-specific review rules. By default it lists the non-archived accepted
// risks and the Valid issues since the last archive; ?rebuild=1 lists every
// verdict of the project, archived included.
// URL contract: /v1/rpc/project-instructions-<id>.md — .md suffix is required.
func (h *Handler) ProjectInstructionsMarkdown(c echo.Context) error {
	param := c.Param("id")
	if !strings.HasSuffix(param, ".md") {
		return echo.NewHTTPError(http.StatusBadRequest, "invalid project id")
	}
	projectID, err := strconv.Atoi(strings.TrimSuffix(param, ".md"))
	if err != nil || projectID <= 0 {
		return echo.NewHTTPError(http.StatusBadRequest, "invalid project id")
	}

	rebuild := c.QueryParam("rebuild") == "1"
	md, err := h.rm.RenderProjectInstructionsMarkdown(c.Request().Context(), h.pm, projectID, rebuild)
	if err != nil {
		if errors.Is(err, reviewer.ErrProjectNotFound) {
			return echo.NewHTTPError(http.StatusNotFound, "project not found")
		}
		return echo.NewHTTPError(http.StatusInternalServerError, err.Error())
	}

	return c.Blob(http.StatusOK, "text/markdown; charset=utf-8", []byte(md))
}
