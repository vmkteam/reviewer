package ctl

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"reviewsrv/pkg/debug"
	"reviewsrv/pkg/rest"
	"reviewsrv/pkg/reviewer"
)

// reviewTypeByPrefix maps R*.md file prefixes to review types.
var reviewTypeByPrefix = map[string]string{
	"R1": "architecture", //nolint:goconst // review-type label
	"R2": "code",         //nolint:goconst // review-type label
	"R3": "security",     //nolint:goconst // review-type label
	"R4": "tests",        //nolint:goconst // review-type label
	"R5": "operability",
}

// UploadClient uploads review data to the reviewsrv server.
type UploadClient struct {
	httpClient *http.Client
	log        *slog.Logger
}

// NewUploadClient creates a new UploadClient.
func NewUploadClient(log *slog.Logger) *UploadClient {
	return &UploadClient{
		httpClient: &http.Client{Timeout: 30 * time.Second},
		log:        log,
	}
}

// do sends an upload request, masking the project key in the URL that
// http.Client quotes in a transport error.
func (c *UploadClient) do(req *http.Request, projectKey string) (*http.Response, error) {
	resp, err := c.httpClient.Do(req)
	var ue *url.Error
	if errors.As(err, &ue) {
		ue.URL = reviewer.MaskKey(ue.URL, projectKey)
	}
	return resp, err
}

// UploadReview uploads review.json and returns the reviewId.
func (c *UploadClient) UploadReview(ctx context.Context, serverURL, projectKey string, draft *rest.ReviewDraft) (int, error) {
	endpoint := fmt.Sprintf("%s/v1/reviewctl/upload/%s/", strings.TrimRight(serverURL, "/"), projectKey)

	body, err := json.Marshal(draft)
	if err != nil {
		return 0, fmt.Errorf("marshal review draft: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return 0, fmt.Errorf("create upload request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.do(req, projectKey)
	if err != nil {
		return 0, fmt.Errorf("upload review: %w", err)
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return 0, fmt.Errorf("read upload response: %w", err)
	}

	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("upload review: HTTP %d: %s", resp.StatusCode, string(respBody))
	}

	reviewID, err := strconv.Atoi(strings.TrimSpace(string(respBody)))
	if err != nil {
		return 0, fmt.Errorf("parse reviewId: %w", err)
	}

	c.log.InfoContext(ctx, "uploaded review", "reviewId", reviewID)

	return reviewID, nil
}

// UploadFile uploads a single review file (markdown content).
func (c *UploadClient) UploadFile(ctx context.Context, serverURL, projectKey string, reviewID int, reviewType string, content []byte) error {
	endpoint := fmt.Sprintf("%s/v1/reviewctl/upload/%s/%d/%s/", strings.TrimRight(serverURL, "/"), projectKey, reviewID, reviewType)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(content))
	if err != nil {
		return fmt.Errorf("create file upload request: %w", err)
	}
	req.Header.Set("Content-Type", "application/octet-stream")

	resp, err := c.do(req, projectKey)
	if err != nil {
		return fmt.Errorf("upload file %s: %w", reviewType, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("upload file %s: HTTP %d: %s", reviewType, resp.StatusCode, string(respBody))
	}

	c.log.InfoContext(ctx, "uploaded file", "reviewId", reviewID, "reviewType", reviewType)

	return nil
}

// UploadAll uploads review.json and all R*.md files.
func (c *UploadClient) UploadAll(ctx context.Context, serverURL, projectKey string, draft *rest.ReviewDraft, mdFiles map[string]string) (int, error) {
	reviewID, err := c.UploadReview(ctx, serverURL, projectKey, draft)
	if err != nil {
		return 0, err
	}

	for reviewType, filePath := range mdFiles {
		content, err := os.ReadFile(filePath)
		if err != nil {
			return reviewID, &reviewCreatedError{reviewID: reviewID, err: fmt.Errorf("read %s: %w", filePath, err)}
		}
		if err := c.UploadFile(ctx, serverURL, projectKey, reviewID, reviewType, content); err != nil {
			return reviewID, &reviewCreatedError{reviewID: reviewID, err: err}
		}
	}

	return reviewID, nil
}

// reviewCreatedError is a failure after the review itself was created, which
// already counted the run as ok on the server; its debug bundle says so.
type reviewCreatedError struct {
	reviewID int
	err      error
}

func (e *reviewCreatedError) Error() string { return e.err.Error() }
func (e *reviewCreatedError) Unwrap() error { return e.err }

// ReadReviewJSON reads and validates review.json from the given directory.
// On validation failure, also returns the parsed draft so the caller can
// surface diagnostic detail without re-reading the file.
func ReadReviewJSON(dir string) (*rest.ReviewDraft, error) {
	path := filepath.Join(dir, "review.json")

	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read review.json: %w", err)
	}

	var draft rest.ReviewDraft
	if err := json.Unmarshal(data, &draft); err != nil {
		return nil, fmt.Errorf("parse review.json (size=%d): %w", len(data), err)
	}

	if err := draft.Validate(); err != nil {
		return &draft, fmt.Errorf("validate review.json: %w", err)
	}

	return &draft, nil
}

// WriteReviewJSON writes the draft back to review.json in dir, so run metadata
// applied only in memory (model, tokens, cost, duration) survives a failed
// upload — a later standalone `reviewctl upload` then sends the same enriched
// draft instead of the bare skeleton.
func WriteReviewJSON(dir string, draft *rest.ReviewDraft) error {
	data, err := json.MarshalIndent(draft, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal review.json: %w", err)
	}
	return reviewer.WriteArtifact(dir, "review.json", data)
}

// DebugMeta carries reviewctl run metadata uploaded alongside artifacts.
type DebugMeta struct {
	MRIid        string
	ExternalID   string
	Runner       string
	Model        string
	ErrorMsg     string
	SourceBranch string
	TargetBranch string
	CommitHash   string
	Status       string  // reviewer.RunStatus*
	Reason       string  // reviewer.RunReason*; empty for an ok run
	CostUsd      float64 // what the run spent, including a failed run
	ReviewID     int     // the review created before the run failed, if any
}

// UploadDebugBundle posts artifacts as a multipart form with each file
// gzip-compressed in its own part. Returns the bundle URL reported by the server.
func (c *UploadClient) UploadDebugBundle(ctx context.Context, serverURL, projectKey string, meta DebugMeta, files map[string][]byte) (string, error) {
	if len(files) == 0 && meta.ErrorMsg == "" {
		return "", nil
	}

	body, contentType, err := buildDebugMultipart(meta, files)
	if err != nil {
		return "", fmt.Errorf("build multipart: %w", err)
	}

	endpoint := fmt.Sprintf("%s/v1/upload/debug/%s/", strings.TrimRight(serverURL, "/"), projectKey)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, body)
	if err != nil {
		return "", fmt.Errorf("create debug upload request: %w", err)
	}
	req.Header.Set("Content-Type", contentType)

	resp, err := c.do(req, projectKey)
	if err != nil {
		return "", fmt.Errorf("post debug bundle: %w", err)
	}
	defer resp.Body.Close()

	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("debug upload: HTTP %d: %s", resp.StatusCode, string(respBody))
	}

	var out struct {
		ID  string `json:"id"`
		URL string `json:"url"`
	}
	if err := json.Unmarshal(respBody, &out); err != nil {
		return "", fmt.Errorf("parse debug response: %w", err)
	}
	return out.URL, nil
}

func buildDebugMultipart(meta DebugMeta, files map[string][]byte) (io.Reader, string, error) {
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)

	// Sorted iteration keeps the wire body stable, which matters for
	// reproducible test fixtures and easier diffing of captured requests.
	fields := []struct {
		name, value string
	}{
		{debug.FieldMRIid, meta.MRIid},
		{debug.FieldExternalID, meta.ExternalID},
		{debug.FieldRunner, meta.Runner},
		{debug.FieldModel, meta.Model},
		{debug.FieldErrorMsg, meta.ErrorMsg},
		{debug.FieldSourceBranch, meta.SourceBranch},
		{debug.FieldTargetBranch, meta.TargetBranch},
		{debug.FieldCommitHash, meta.CommitHash},
		{debug.FieldStatus, meta.Status},
		{debug.FieldReason, meta.Reason},
		{debug.FieldCostUsd, formatCost(meta.CostUsd)},
		{debug.FieldReviewID, formatID(meta.ReviewID)},
	}
	for _, f := range fields {
		if f.value == "" {
			continue
		}
		if err := mw.WriteField(f.name, f.value); err != nil {
			return nil, "", fmt.Errorf("write field %s: %w", f.name, err)
		}
	}

	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, name := range names {
		part, err := mw.CreateFormFile("file", name+".gz")
		if err != nil {
			return nil, "", fmt.Errorf("create part %s: %w", name, err)
		}
		gw := gzip.NewWriter(part)
		if _, err := gw.Write(files[name]); err != nil {
			return nil, "", fmt.Errorf("gzip %s: %w", name, err)
		}
		if err := gw.Close(); err != nil {
			return nil, "", fmt.Errorf("close gzip %s: %w", name, err)
		}
	}

	if err := mw.Close(); err != nil {
		return nil, "", fmt.Errorf("close multipart: %w", err)
	}
	return &buf, mw.FormDataContentType(), nil
}

// formatCost renders a dollar cost for a form field; "" (field omitted) for zero.
func formatCost(usd float64) string {
	if usd <= 0 {
		return ""
	}
	return strconv.FormatFloat(usd, 'f', -1, 64)
}

// formatID renders an optional id for a form field; "" when unset.
func formatID(id int) string {
	if id <= 0 {
		return ""
	}
	return strconv.Itoa(id)
}

// reviewArtifactFiles are the fixed-name outputs a runner writes into the review
// directory (the R*.md bodies are matched separately by FindMDFiles). The
// canonical set lives in the reviewer package, shared with the direct runner's
// diff/walk excludes.
var reviewArtifactFiles = reviewer.ReviewArtifactFiles

// CollectDebugArtifacts reads the artifacts that reviewctl writes during a run.
// Missing files are silently skipped — the caller wants whatever is on disk.
func CollectDebugArtifacts(dir string) map[string][]byte {
	if dir == "" { // a run with no working dir of its own, e.g. a failed panel
		return nil
	}
	out := make(map[string][]byte, len(reviewArtifactFiles)+len(reviewTypeByPrefix))

	for _, name := range reviewArtifactFiles {
		if data, err := reviewer.ReadArtifact(dir, name); err == nil {
			out[name] = data
		}
	}

	mdFiles, err := FindMDFiles(dir)
	if err != nil {
		return out
	}
	for _, path := range mdFiles {
		if data, err := reviewer.ReadArtifact(dir, filepath.Base(path)); err == nil {
			out[filepath.Base(path)] = data
		}
	}

	return out
}

// CleanReviewArtifacts removes the outputs a previous run left in dir (review.json,
// review.html, the R*.md bodies and the runner session logs) so the next run starts
// on a clean tree. Without this the runner's glob/grep/read tools surface a prior
// run's output as if it were part of the codebase under review — a leftover
// review.html even anchors the model on the PREVIOUS review's findings. Best-effort:
// absent files are fine; any real removal errors are joined and returned for logging.
// Every R*.md goes, links too: one the checkout ships would be read as a review
// body, or written through.
func CleanReviewArtifacts(dir string) error {
	paths := []string{filepath.Join(dir, reviewer.ReviewArtifactHTML)} // rendered post-upload, not in reviewArtifactFiles (debug bundles don't need it)
	for _, name := range reviewArtifactFiles {
		paths = append(paths, filepath.Join(dir, name))
	}
	if entries, err := os.ReadDir(dir); err == nil {
		for _, e := range entries {
			if reviewTypeOf(e.Name()) != "" && !e.IsDir() {
				paths = append(paths, filepath.Join(dir, e.Name()))
			}
		}
	}

	var errs []error
	for _, p := range paths {
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// FindMDFiles scans the directory for R*.md files and returns a map of reviewType → filepath.
func FindMDFiles(dir string) (map[string]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("read directory: %w", err)
	}

	result := make(map[string]string)
	for _, e := range entries {
		if !e.Type().IsRegular() {
			continue
		}
		if reviewType := reviewTypeOf(e.Name()); reviewType != "" {
			result[reviewType] = filepath.Join(dir, e.Name())
		}
	}

	return result, nil
}

// reviewTypeOf is the review type of an R*.md name, or "" when it is not one.
func reviewTypeOf(name string) string {
	if !strings.HasSuffix(name, ".md") {
		return ""
	}
	for prefix, reviewType := range reviewTypeByPrefix {
		if strings.HasPrefix(name, prefix+".") {
			return reviewType
		}
	}
	return ""
}
