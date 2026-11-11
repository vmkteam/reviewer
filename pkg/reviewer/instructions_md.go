package reviewer

import (
	"bytes"
	_ "embed"
	"fmt"
	"slices"
	"text/template"

	"reviewsrv/pkg/db"
)

//go:embed instructions_md.tmpl
var instructionsMarkdownTmpl string

var instructionsMarkdownTemplate = template.Must(template.New("instructions_markdown").
	Funcs(markdownTemplateFuncs()).
	Parse(instructionsMarkdownTmpl))

type reviewTypeGroup struct {
	ReviewType string
	Issues     Issues
}

type instructionsMarkdownData struct {
	Project       *Project
	Instructions  string
	Groups        []reviewTypeGroup
	Total         int
	Valid         int
	FalsePositive int
	Ignored       int
	Truncated     bool
	Limit         int
}

// BuildInstructionsMarkdown renders the project's current instructions and its
// issues with a team verdict (Valid, False positive, Ignored) as a markdown
// document for an LLM to update project-specific review instructions.
// truncated indicates the issue list was capped at ProjectInstructionsIssueLimit.
func BuildInstructionsMarkdown(project *Project, issues Issues, truncated bool) (string, error) {
	data := instructionsMarkdownData{
		Project:      project,
		Instructions: derefString(project.Instructions),
		Groups:       groupByReviewType(issues),
		Total:        len(issues),
		Truncated:    truncated,
		Limit:        ProjectInstructionsIssueLimit,
	}
	for _, issue := range issues {
		switch issue.StatusID {
		case db.StatusValid:
			data.Valid++
		case db.StatusFalsePositive:
			data.FalsePositive++
		case db.StatusIgnored:
			data.Ignored++
		}
	}

	var buf bytes.Buffer
	if err := instructionsMarkdownTemplate.Execute(&buf, data); err != nil {
		return "", fmt.Errorf("render instructions markdown: %w", err)
	}
	return buf.String(), nil
}

// groupByReviewType buckets issues by ReviewFile.ReviewType, ordering buckets
// by the canonical ReviewTypes order; unknown/empty types fall to the end.
func groupByReviewType(issues Issues) []reviewTypeGroup {
	buckets := make(map[string]Issues)
	for _, issue := range issues {
		rt := ""
		if issue.ReviewFile != nil {
			rt = issue.ReviewFile.ReviewType
		}
		buckets[rt] = append(buckets[rt], issue)
	}

	groups := make([]reviewTypeGroup, 0, len(buckets))
	for _, rt := range ReviewTypes {
		if items, ok := buckets[rt]; ok {
			groups = append(groups, reviewTypeGroup{ReviewType: rt, Issues: items})
			delete(buckets, rt)
		}
	}
	rest := make([]string, 0, len(buckets))
	for rt := range buckets {
		rest = append(rest, rt)
	}
	slices.Sort(rest)
	for _, rt := range rest {
		groups = append(groups, reviewTypeGroup{ReviewType: rt, Issues: buckets[rt]})
	}
	return groups
}
