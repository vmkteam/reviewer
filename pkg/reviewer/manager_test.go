package reviewer

import (
	"context"
	"slices"
	"strconv"
	"testing"
	"time"

	"reviewsrv/pkg/db"
	"reviewsrv/pkg/db/test"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newTestReviewManager(t *testing.T) (*ReviewManager, db.DB) {
	dbc, _ := test.Setup(t)
	return NewReviewManager(dbc), dbc
}

func createTestProject(t *testing.T, dbc db.DB) (*Project, test.Cleaner) {
	pr, cl := test.Project(t, dbc, nil, test.WithProjectRelations, test.WithFakeProject)
	return NewProject(pr), cl
}

func cleanupReview(t *testing.T, dbc db.DB, rv *Review) {
	t.Cleanup(func() {
		ctx := context.Background()
		for _, rf := range rv.ReviewFiles {
			for _, iss := range rf.Issues {
				dbc.ModelContext(ctx, &db.Issue{ID: iss.ID}).WherePK().Delete()
			}
			dbc.ModelContext(ctx, &db.ReviewFile{ID: rf.ID}).WherePK().Delete()
		}
		dbc.ModelContext(ctx, &db.Review{ID: rv.ID}).WherePK().Delete()
	})
}

func createTestReview(t *testing.T, rm *ReviewManager, pr *Project) *Review {
	rv := &Review{
		Review: db.Review{
			Title:        "Test Review",
			Description:  "Test Description",
			ExternalID:   "MR-123",
			CommitHash:   "abc123",
			SourceBranch: "feature/test",
			TargetBranch: "main",
			Author:       "tester",
			CreatedAt:    time.Now(),
			DurationMS:   1000,
		},
		ReviewFiles: ReviewFiles{
			{
				ReviewFile: db.ReviewFile{ReviewType: ReviewTypeCode, Content: "code review content", Summary: "code summary"},
				Issues: Issues{
					{db.Issue{Title: "Missing error check", Severity: SeverityHigh, IssueType: "error-handling", Description: "desc", Content: "content", File: "main.go", Lines: "10-15"}},
					{db.Issue{Title: "Unused var", Severity: SeverityLow, IssueType: "naming", Description: "desc2", Content: "content2", File: "main.go", Lines: "20"}},
				},
			},
			{
				ReviewFile: db.ReviewFile{ReviewType: ReviewTypeSecurity, Content: "security review content", Summary: "security summary"},
				Issues: Issues{
					{db.Issue{Title: "SQL injection", Severity: SeverityCritical, IssueType: "security", Description: "desc3", Content: "content3", File: "db.go", Lines: "50-55"}},
				},
			},
		},
	}

	created, err := rm.CreateReview(t.Context(), pr, rv)
	require.NoError(t, err)
	return created
}

// createRoleReview persists a minimal review with an explicit reviewRole and
// externalId so multi-review filtering/linking can be exercised.
func createRoleReview(t *testing.T, rm *ReviewManager, pr *Project, role, externalID string) *Review {
	rv := &Review{
		Review: db.Review{
			Title:      role,
			ExternalID: externalID,
			Author:     "tester",
			CreatedAt:  time.Now(),
			ReviewRole: role,
			ModelInfo:  db.ReviewModelInfo{Model: "opus", CostUsd: 1.5},
		},
		ReviewFiles: ReviewFiles{
			{ReviewFile: db.ReviewFile{ReviewType: ReviewTypeCode, Summary: "s"}},
		},
	}
	created, err := rm.CreateReview(t.Context(), pr, rv)
	require.NoError(t, err)
	return created
}

// cleanupReviews tears down reviews regardless of parent/child link order:
// parentReviewId is ON DELETE RESTRICT, so it first nulls every link, then
// deletes files/issues/reviews.
func cleanupReviews(t *testing.T, dbc db.DB, reviews ...*Review) {
	t.Cleanup(func() {
		ctx := context.Background()
		for _, rv := range reviews {
			dbc.ExecContext(ctx, `UPDATE reviews SET "parentReviewId" = NULL WHERE "reviewId" = ?`, rv.ID)
		}
		for _, rv := range reviews {
			for _, rf := range rv.ReviewFiles {
				for _, iss := range rf.Issues {
					dbc.ModelContext(ctx, &db.Issue{ID: iss.ID}).WherePK().Delete()
				}
				dbc.ModelContext(ctx, &db.ReviewFile{ID: rf.ID}).WherePK().Delete()
			}
			dbc.ModelContext(ctx, &db.Review{ID: rv.ID}).WherePK().Delete()
		}
	})
}

func reviewIDs(reviews Reviews) []int {
	ids := make([]int, len(reviews))
	for i := range reviews {
		ids[i] = reviews[i].ID
	}
	return ids
}

func assertParent(t *testing.T, dbc db.DB, reviewID, wantParentID int) {
	t.Helper()
	got := db.Review{ID: reviewID}
	require.NoError(t, dbc.ModelContext(context.Background(), &got).WherePK().Select())
	require.NotNil(t, got.ParentReviewID)
	assert.Equal(t, wantParentID, *got.ParentReviewID)
}

func TestDBReviewManager_MembersFilteredFromLists(t *testing.T) {
	rm, dbc := newTestReviewManager(t)
	pr, prCl := createTestProject(t, dbc)
	t.Cleanup(prCl)

	single := createRoleReview(t, rm, pr, ReviewRoleSingle, "MR-1")
	fusion := createRoleReview(t, rm, pr, ReviewRoleFusion, "MR-1")
	member := createRoleReview(t, rm, pr, ReviewRoleMember, "MR-1")
	cleanupReviews(t, dbc, single, fusion, member)

	t.Run("default list excludes members", func(t *testing.T) {
		reviews, err := rm.ListReviews(t.Context(), &ReviewSearch{ProjectID: pr.ID}, 100)
		require.NoError(t, err)
		ids := reviewIDs(reviews)
		assert.Contains(t, ids, single.ID)
		assert.Contains(t, ids, fusion.ID)
		assert.NotContains(t, ids, member.ID)
	})

	t.Run("count excludes members", func(t *testing.T) {
		count, err := rm.CountReviews(t.Context(), &ReviewSearch{ProjectID: pr.ID})
		require.NoError(t, err)
		assert.Equal(t, 2, count) // single + fusion; member hidden
	})

	t.Run("IncludeMembers opts members back in", func(t *testing.T) {
		reviews, err := rm.ListReviews(t.Context(), &ReviewSearch{ProjectID: pr.ID, IncludeMembers: true}, 100)
		require.NoError(t, err)
		assert.Contains(t, reviewIDs(reviews), member.ID)
	})

	t.Run("a member is still reachable by id", func(t *testing.T) {
		got, err := rm.GetReview(t.Context(), member.ID)
		require.NoError(t, err)
		require.NotNil(t, got)
		assert.Equal(t, ReviewRoleMember, got.ReviewRole)
	})
}

func TestDBReviewManager_LinkMembers(t *testing.T) {
	rm, dbc := newTestReviewManager(t)
	pr, prCl := createTestProject(t, dbc)
	t.Cleanup(prCl)

	t.Run("links same-project members and is idempotent", func(t *testing.T) {
		m1 := createRoleReview(t, rm, pr, ReviewRoleMember, "MR-link")
		m2 := createRoleReview(t, rm, pr, ReviewRoleMember, "MR-link")
		fusion := createRoleReview(t, rm, pr, ReviewRoleFusion, "MR-link")
		cleanupReviews(t, dbc, m1, m2, fusion)

		require.NoError(t, rm.LinkMembers(t.Context(), pr.ID, fusion.ID, []int{m1.ID, m2.ID}))
		assertParent(t, dbc, m1.ID, fusion.ID)
		assertParent(t, dbc, m2.ID, fusion.ID)

		// Re-link is a no-op: members already parented to this fusion still match.
		require.NoError(t, rm.LinkMembers(t.Context(), pr.ID, fusion.ID, []int{m1.ID, m2.ID}))
		assertParent(t, dbc, m1.ID, fusion.ID)
	})

	t.Run("rejects a non-member review", func(t *testing.T) {
		single := createRoleReview(t, rm, pr, ReviewRoleSingle, "MR-nm")
		fusion := createRoleReview(t, rm, pr, ReviewRoleFusion, "MR-nm")
		cleanupReviews(t, dbc, single, fusion)

		err := rm.LinkMembers(t.Context(), pr.ID, fusion.ID, []int{single.ID})
		require.Error(t, err)
	})

	t.Run("rejects a foreign-project member", func(t *testing.T) {
		other, otherCl := createTestProject(t, dbc)
		t.Cleanup(otherCl)
		foreign := createRoleReview(t, rm, other, ReviewRoleMember, "MR-fp")
		fusion := createRoleReview(t, rm, pr, ReviewRoleFusion, "MR-fp")
		cleanupReviews(t, dbc, foreign, fusion)

		err := rm.LinkMembers(t.Context(), pr.ID, fusion.ID, []int{foreign.ID})
		require.Error(t, err)

		got := db.Review{ID: foreign.ID}
		require.NoError(t, dbc.ModelContext(t.Context(), &got).WherePK().Select())
		assert.Nil(t, got.ParentReviewID, "foreign member stays unlinked")
	})

	t.Run("refuses to steal a member parented elsewhere", func(t *testing.T) {
		m := createRoleReview(t, rm, pr, ReviewRoleMember, "MR-steal")
		f1 := createRoleReview(t, rm, pr, ReviewRoleFusion, "MR-steal")
		f2 := createRoleReview(t, rm, pr, ReviewRoleFusion, "MR-steal")
		cleanupReviews(t, dbc, m, f1, f2)

		require.NoError(t, rm.LinkMembers(t.Context(), pr.ID, f1.ID, []int{m.ID}))
		err := rm.LinkMembers(t.Context(), pr.ID, f2.ID, []int{m.ID})
		require.Error(t, err)
		assertParent(t, dbc, m.ID, f1.ID) // still f1
	})
}

func TestDBReviewManager_CreateReviewWithMembersAtomic(t *testing.T) {
	rm, dbc := newTestReviewManager(t)
	pr, prCl := createTestProject(t, dbc)
	t.Cleanup(prCl)

	member := createRoleReview(t, rm, pr, ReviewRoleMember, "MR-atomic")
	cleanupReviews(t, dbc, member)

	t.Run("rolls the fusion back on a bad member id", func(t *testing.T) {
		fm := &Review{
			Review:      db.Review{Title: "fusion", ExternalID: "MR-atomic", CreatedAt: time.Now(), ReviewRole: ReviewRoleFusion},
			ReviewFiles: ReviewFiles{{ReviewFile: db.ReviewFile{ReviewType: ReviewTypeCode, Summary: "s"}}},
		}
		// -1 never matches → LinkMembers errors → the whole tx rolls back.
		_, err := rm.CreateReviewWithMembers(t.Context(), pr, fm, []int{member.ID, -1})
		require.Error(t, err)

		// No fusion leaked, and the valid member is untouched (not parented).
		count, err := rm.CountReviews(t.Context(), &ReviewSearch{ProjectID: pr.ID})
		require.NoError(t, err)
		assert.Equal(t, 0, count, "fusion must not be committed")

		got := db.Review{ID: member.ID}
		require.NoError(t, dbc.ModelContext(t.Context(), &got).WherePK().Select())
		assert.Nil(t, got.ParentReviewID)
	})

	t.Run("commits fusion and links members together", func(t *testing.T) {
		fm := &Review{
			Review:      db.Review{Title: "fusion", ExternalID: "MR-atomic", CreatedAt: time.Now(), ReviewRole: ReviewRoleFusion},
			ReviewFiles: ReviewFiles{{ReviewFile: db.ReviewFile{ReviewType: ReviewTypeCode, Summary: "s"}}},
		}
		fusion, err := rm.CreateReviewWithMembers(t.Context(), pr, fm, []int{member.ID})
		require.NoError(t, err)
		// Clean fusion + member together so the parentReviewId link is nulled before
		// either row is deleted (the link is ON DELETE RESTRICT).
		cleanupReviews(t, dbc, fusion, member)
		assertParent(t, dbc, member.ID, fusion.ID)
	})
}

func TestDBReviewManager_ListMembers(t *testing.T) {
	rm, dbc := newTestReviewManager(t)
	pr, prCl := createTestProject(t, dbc)
	t.Cleanup(prCl)

	m1 := createRoleReview(t, rm, pr, ReviewRoleMember, "MR-lm")
	m2 := createRoleReview(t, rm, pr, ReviewRoleMember, "MR-lm")
	fusion := createRoleReview(t, rm, pr, ReviewRoleFusion, "MR-lm")
	cleanupReviews(t, dbc, m1, m2, fusion)
	require.NoError(t, rm.LinkMembers(t.Context(), pr.ID, fusion.ID, []int{m1.ID, m2.ID}))

	members, err := rm.ListMembers(t.Context(), pr.ID, fusion.ID)
	require.NoError(t, err)
	assert.ElementsMatch(t, []int{m1.ID, m2.ID}, reviewIDs(members))
	for _, m := range members {
		assert.NotEmpty(t, m.ReviewFiles, "panel member carries review files for the breakdown")
		assert.Equal(t, "opus", m.ModelInfo.Model)
	}
}

func TestDBReviewManager_MembersExcludedFromAggregations(t *testing.T) {
	rm, dbc := newTestReviewManager(t)
	pr, prCl := createTestProject(t, dbc)
	t.Cleanup(prCl)

	single := createRoleReview(t, rm, pr, ReviewRoleSingle, "MR-agg")
	member := createRoleReview(t, rm, pr, ReviewRoleMember, "MR-agg") // higher id than single
	cleanupReviews(t, dbc, single, member)

	t.Run("ProjectsStats ignores members", func(t *testing.T) {
		stats, err := rm.ProjectsStats(t.Context())
		require.NoError(t, err)
		require.Contains(t, stats, pr.ID)
		assert.Equal(t, 1, stats[pr.ID].ReviewCount, "only the single review counts")
	})

	t.Run("FillLastVersions ignores members", func(t *testing.T) {
		reviews := Reviews{*single}
		require.NoError(t, rm.FillLastVersions(t.Context(), reviews))
		// The only non-member with this externalId is `single` itself → no newer
		// version. Without the filter, the higher-id member would be picked.
		assert.Nil(t, reviews[0].LastVersionReviewID)
	})
}

func TestDBReviewManager_CreateReview(t *testing.T) {
	rm, dbc := newTestReviewManager(t)
	pr, prCl := createTestProject(t, dbc)
	t.Cleanup(prCl)

	t.Run("create with files and issues", func(t *testing.T) {
		rv := createTestReview(t, rm, pr)
		cleanupReview(t, dbc, rv)

		assert.NotZero(t, rv.ID)
		assert.Equal(t, pr.ID, rv.ProjectID)
		assert.Equal(t, pr.PromptID, rv.PromptID)
		assert.Equal(t, db.StatusEnabled, rv.StatusID)
		assert.Equal(t, "red", rv.TrafficLight) // 1 critical

		assert.Len(t, rv.ReviewFiles, 2)
		for _, rf := range rv.ReviewFiles {
			assert.NotZero(t, rf.ID)
			assert.Equal(t, rv.ID, rf.ReviewID)
			assert.Equal(t, db.StatusEnabled, rf.StatusID)
			for _, iss := range rf.Issues {
				assert.NotZero(t, iss.ID)
				assert.Equal(t, rv.ID, iss.ReviewID)
				assert.Equal(t, rf.ID, iss.ReviewFileID)
				assert.Equal(t, db.StatusEnabled, iss.StatusID)
			}
		}

		// code file stats
		codeFile := rv.ReviewFiles[0]
		assert.Equal(t, db.ReviewFileIssueStats{High: 1, Low: 1, Total: 2}, codeFile.IssueStats)
		assert.Equal(t, "yellow", codeFile.TrafficLight)

		// security file stats
		secFile := rv.ReviewFiles[1]
		assert.Equal(t, db.ReviewFileIssueStats{Critical: 1, Total: 1}, secFile.IssueStats)
		assert.Equal(t, "red", secFile.TrafficLight)
	})

	t.Run("duplicate reviewType error", func(t *testing.T) {
		rv := &Review{
			ReviewFiles: ReviewFiles{
				{ReviewFile: db.ReviewFile{ReviewType: ReviewTypeCode}},
				{ReviewFile: db.ReviewFile{ReviewType: ReviewTypeCode}},
			},
		}

		_, err := rm.CreateReview(t.Context(), pr, rv)
		assert.ErrorIs(t, err, ErrDuplicateReviewType)
	})
}

func TestDBReviewManager_GetReview(t *testing.T) {
	rm, dbc := newTestReviewManager(t)
	pr, prCl := createTestProject(t, dbc)
	t.Cleanup(prCl)

	rv := createTestReview(t, rm, pr)
	cleanupReview(t, dbc, rv)

	t.Run("found with files and issues", func(t *testing.T) {
		got, err := rm.GetReview(t.Context(), rv.ID)
		require.NoError(t, err)
		require.NotNil(t, got)

		assert.Equal(t, rv.ID, got.ID)
		assert.Equal(t, rv.Title, got.Title)
		assert.Len(t, got.ReviewFiles, 2)

		totalIssues := 0
		for _, rf := range got.ReviewFiles {
			totalIssues += len(rf.Issues)
		}
		assert.Equal(t, 3, totalIssues)
	})

	t.Run("not found", func(t *testing.T) {
		got, err := rm.GetReview(t.Context(), -1)
		require.NoError(t, err)
		assert.Nil(t, got)
	})
}

func TestDBReviewManager_ListReviews(t *testing.T) {
	rm, dbc := newTestReviewManager(t)
	pr, prCl := createTestProject(t, dbc)
	t.Cleanup(prCl)

	rv1 := createTestReview(t, rm, pr)
	rv2 := createTestReview(t, rm, pr)
	cleanupReview(t, dbc, rv1)
	cleanupReview(t, dbc, rv2)

	t.Run("by projectID", func(t *testing.T) {
		reviews, err := rm.ListReviews(t.Context(), &ReviewSearch{ProjectID: pr.ID}, 100)
		require.NoError(t, err)
		assert.GreaterOrEqual(t, len(reviews), 2)

		for _, r := range reviews {
			assert.Equal(t, pr.ID, r.ProjectID)
			assert.NotNil(t, r.ReviewFiles)
		}
	})

	t.Run("cursor pagination", func(t *testing.T) {
		reviews, err := rm.ListReviews(t.Context(), &ReviewSearch{ProjectID: pr.ID}, 1)
		require.NoError(t, err)
		assert.Len(t, reviews, 1)

		// next page
		reviews2, err := rm.ListReviews(t.Context(), &ReviewSearch{ProjectID: pr.ID, FromReviewID: &reviews[0].ID}, 1)
		require.NoError(t, err)
		assert.Len(t, reviews2, 1)
		assert.Less(t, reviews2[0].ID, reviews[0].ID)
	})

	t.Run("filter by author", func(t *testing.T) {
		author := "tester"
		reviews, err := rm.ListReviews(t.Context(), &ReviewSearch{ProjectID: pr.ID, Author: &author}, 100)
		require.NoError(t, err)
		for _, r := range reviews {
			assert.Equal(t, "tester", r.Author)
		}
	})
}

func TestDBReviewManager_CountReviews(t *testing.T) {
	rm, dbc := newTestReviewManager(t)
	pr, prCl := createTestProject(t, dbc)
	t.Cleanup(prCl)

	rv := createTestReview(t, rm, pr)
	cleanupReview(t, dbc, rv)

	count, err := rm.CountReviews(t.Context(), &ReviewSearch{ProjectID: pr.ID})
	require.NoError(t, err)
	assert.GreaterOrEqual(t, count, 1)
}

func TestDBReviewManager_ReviewFileByKey(t *testing.T) {
	rm, dbc := newTestReviewManager(t)
	pr, prCl := createTestProject(t, dbc)
	t.Cleanup(prCl)

	rv := createTestReview(t, rm, pr)
	cleanupReview(t, dbc, rv)

	t.Run("found", func(t *testing.T) {
		rf, err := rm.ReviewFileByKey(t.Context(), rv.ID, ReviewTypeCode, pr.ID)
		require.NoError(t, err)
		require.NotNil(t, rf)
		assert.Equal(t, ReviewTypeCode, rf.ReviewType)
		assert.Equal(t, rv.ID, rf.ReviewID)
	})

	t.Run("invalid review type", func(t *testing.T) {
		_, err := rm.ReviewFileByKey(t.Context(), rv.ID, "invalid", pr.ID)
		assert.ErrorIs(t, err, ErrInvalidReviewType)
	})

	t.Run("wrong project", func(t *testing.T) {
		rf, err := rm.ReviewFileByKey(t.Context(), rv.ID, ReviewTypeCode, -1)
		require.NoError(t, err)
		assert.Nil(t, rf)
	})
}

func TestDBReviewManager_UpdateReviewFileContent(t *testing.T) {
	rm, dbc := newTestReviewManager(t)
	pr, prCl := createTestProject(t, dbc)
	t.Cleanup(prCl)

	rv := createTestReview(t, rm, pr)
	cleanupReview(t, dbc, rv)

	rf, err := rm.ReviewFileByKey(t.Context(), rv.ID, ReviewTypeCode, pr.ID)
	require.NoError(t, err)
	require.NotNil(t, rf)

	newContent := "updated content here"
	ok, err := rm.UpdateReviewFileContent(t.Context(), rf, newContent)
	require.NoError(t, err)
	assert.True(t, ok)

	// verify
	rf2, err := rm.ReviewFileByKey(t.Context(), rv.ID, ReviewTypeCode, pr.ID)
	require.NoError(t, err)
	assert.Equal(t, newContent, rf2.Content)
}

func TestDBReviewManager_ProjectsStats(t *testing.T) {
	rm, dbc := newTestReviewManager(t)
	pr, prCl := createTestProject(t, dbc)
	t.Cleanup(prCl)

	rv := createTestReview(t, rm, pr)
	cleanupReview(t, dbc, rv)

	stats, err := rm.ProjectsStats(t.Context())
	require.NoError(t, err)
	require.Contains(t, stats, pr.ID)

	ps := stats[pr.ID]
	assert.Equal(t, pr.ID, ps.ProjectID)
	assert.GreaterOrEqual(t, ps.ReviewCount, 1)
	assert.Equal(t, "tester", ps.Author)
	assert.NotEmpty(t, ps.TrafficLight)
}

func ensureIssueStatuses(t *testing.T, dbc db.DB) {
	t.Helper()
	_, err := dbc.ExecContext(t.Context(), `INSERT INTO "statuses" ("statusId", "title", "alias") VALUES (4, 'Valid', 'valid'), (5, 'FalsePositive', 'falsePositive'), (6, 'Ignored', 'ignored') ON CONFLICT DO NOTHING`)
	require.NoError(t, err)
}

func TestDBReviewManager_SetFeedback(t *testing.T) {
	rm, dbc := newTestReviewManager(t)
	ensureIssueStatuses(t, dbc)
	pr, prCl := createTestProject(t, dbc)
	t.Cleanup(prCl)

	rv := createTestReview(t, rm, pr)
	cleanupReview(t, dbc, rv)

	issueID := rv.ReviewFiles[0].Issues[0].ID

	t.Run("set false positive", func(t *testing.T) {
		ok, err := rm.SetFeedback(t.Context(), issueID, db.StatusFalsePositive)
		require.NoError(t, err)
		assert.True(t, ok)

		iss, err := rm.IssueByID(t.Context(), issueID)
		require.NoError(t, err)
		assert.Equal(t, db.StatusFalsePositive, iss.StatusID)
		assert.NotNil(t, iss.ProcessedAt)
	})

	t.Run("set valid", func(t *testing.T) {
		ok, err := rm.SetFeedback(t.Context(), issueID, db.StatusValid)
		require.NoError(t, err)
		assert.True(t, ok)

		iss, err := rm.IssueByID(t.Context(), issueID)
		require.NoError(t, err)
		assert.Equal(t, db.StatusValid, iss.StatusID)
		assert.NotNil(t, iss.ProcessedAt)
	})

	t.Run("set ignored", func(t *testing.T) {
		ok, err := rm.SetFeedback(t.Context(), issueID, db.StatusIgnored)
		require.NoError(t, err)
		assert.True(t, ok)

		iss, err := rm.IssueByID(t.Context(), issueID)
		require.NoError(t, err)
		assert.Equal(t, db.StatusIgnored, iss.StatusID)
		assert.NotNil(t, iss.ProcessedAt)
	})

	t.Run("reset to unprocessed", func(t *testing.T) {
		ok, err := rm.SetFeedback(t.Context(), issueID, db.StatusEnabled)
		require.NoError(t, err)
		assert.True(t, ok)

		iss, err := rm.IssueByID(t.Context(), issueID)
		require.NoError(t, err)
		assert.Equal(t, db.StatusEnabled, iss.StatusID)
		assert.Nil(t, iss.ProcessedAt)
	})
}

func TestDBReviewManager_ListIssues(t *testing.T) {
	rm, dbc := newTestReviewManager(t)
	pr, prCl := createTestProject(t, dbc)
	t.Cleanup(prCl)

	rv := createTestReview(t, rm, pr)
	cleanupReview(t, dbc, rv)

	issues, err := rm.ListIssues(t.Context(), &IssueSearch{ReviewID: rv.ID}, 100)
	require.NoError(t, err)
	assert.Len(t, issues, 3)
}

func TestDBReviewManager_CountIssues(t *testing.T) {
	rm, dbc := newTestReviewManager(t)
	pr, prCl := createTestProject(t, dbc)
	t.Cleanup(prCl)

	rv := createTestReview(t, rm, pr)
	cleanupReview(t, dbc, rv)

	count, err := rm.CountIssues(t.Context(), &IssueSearch{ReviewID: rv.ID})
	require.NoError(t, err)
	assert.Equal(t, 3, count)
}

func TestDBReviewManager_ListIssuesByProject(t *testing.T) {
	rm, dbc := newTestReviewManager(t)
	pr, prCl := createTestProject(t, dbc)
	t.Cleanup(prCl)

	rv := createTestReview(t, rm, pr)
	cleanupReview(t, dbc, rv)

	issues, err := rm.ListIssuesByProject(t.Context(), &IssueSearch{ProjectID: &pr.ID}, 100)
	require.NoError(t, err)
	assert.GreaterOrEqual(t, len(issues), 3)

	// verify sorted by ID ASC
	for i := 1; i < len(issues); i++ {
		assert.Less(t, issues[i-1].ID, issues[i].ID)
	}
}

// collectIssueIDs returns all issue IDs from a review's files in stable order.
func collectIssueIDs(rv *Review) []int {
	var ids []int
	for _, rf := range rv.ReviewFiles {
		for _, iss := range rf.Issues {
			ids = append(ids, iss.ID)
		}
	}
	return ids
}

func TestDBReviewManager_ListValidIssues(t *testing.T) {
	rm, dbc := newTestReviewManager(t)
	pr, prCl := createTestProject(t, dbc)
	t.Cleanup(prCl)

	rv := createTestReview(t, rm, pr)
	cleanupReview(t, dbc, rv)

	issueIDs := collectIssueIDs(rv)
	require.GreaterOrEqual(t, len(issueIDs), 3, "fixture must have at least 3 issues")

	ctx := t.Context()
	_, err := rm.SetFeedback(ctx, issueIDs[0], db.StatusValid)
	require.NoError(t, err)
	_, err = rm.SetFeedback(ctx, issueIDs[1], db.StatusIgnored)
	require.NoError(t, err)
	// issueIDs[2] stays at StatusEnabled

	t.Run("returns only valid issues for the review", func(t *testing.T) {
		got, err := rm.ListValidIssues(ctx, rv.ID)
		require.NoError(t, err)
		assert.Len(t, got, 1)
		assert.Equal(t, issueIDs[0], got[0].ID)
		assert.Equal(t, db.StatusValid, got[0].StatusID)
	})

	t.Run("does not leak issues from other reviews", func(t *testing.T) {
		otherRv := createTestReview(t, rm, pr)
		cleanupReview(t, dbc, otherRv)

		otherIDs := collectIssueIDs(otherRv)
		require.NotEmpty(t, otherIDs)
		_, err := rm.SetFeedback(ctx, otherIDs[0], db.StatusValid)
		require.NoError(t, err)

		got, err := rm.ListValidIssues(ctx, rv.ID)
		require.NoError(t, err)
		assert.Len(t, got, 1, "ListValidIssues must filter by reviewID")
		assert.Equal(t, rv.ID, got[0].ReviewID)
	})
}

func TestDBReviewManager_RenderFixMarkdown(t *testing.T) {
	rm, dbc := newTestReviewManager(t)
	pm := NewProjectManager(dbc)

	t.Run("review not found returns ErrReviewNotFound", func(t *testing.T) {
		_, err := rm.RenderFixMarkdown(t.Context(), pm, -1)
		assert.ErrorIs(t, err, ErrReviewNotFound)
	})

	t.Run("happy path renders valid issues with disclaimer", func(t *testing.T) {
		pr, prCl := createTestProject(t, dbc)
		t.Cleanup(prCl)

		rv := createTestReview(t, rm, pr)
		cleanupReview(t, dbc, rv)

		firstIssueID := collectIssueIDs(rv)[0]
		_, err := rm.SetFeedback(t.Context(), firstIssueID, db.StatusValid)
		require.NoError(t, err)

		md, err := rm.RenderFixMarkdown(t.Context(), pm, rv.ID)
		require.NoError(t, err)
		assert.Contains(t, md, "# Fix valid issues from review: "+rv.Title)
		assert.Contains(t, md, "- **Valid issues:** 1")
		assert.Contains(t, md, "**Security note:**")
		assert.Contains(t, md, "## Issues")
	})

	t.Run("disabled project returns ErrReviewNotFound", func(t *testing.T) {
		// ProjectManager.repo is WithEnabledOnly, so a review pointing to a
		// disabled project behaves the same as a missing project.
		disabledProject := &db.Project{StatusID: db.StatusDisabled}
		pr, prCl := test.Project(t, dbc, disabledProject, test.WithProjectRelations, test.WithFakeProject)
		t.Cleanup(prCl)

		rv := createTestReview(t, rm, NewProject(pr))
		cleanupReview(t, dbc, rv)

		_, err := rm.RenderFixMarkdown(t.Context(), pm, rv.ID)
		assert.ErrorIs(t, err, ErrReviewNotFound)
	})
}

func TestDBReviewManager_ArchiveProjectAcceptedRisks(t *testing.T) {
	rm, dbc := newTestReviewManager(t)
	ensureIssueStatuses(t, dbc)
	pr, prCl := createTestProject(t, dbc)
	t.Cleanup(prCl)

	rv := createTestReview(t, rm, pr)
	cleanupReview(t, dbc, rv)

	ctx := t.Context()
	ids := collectIssueIDs(rv)
	require.GreaterOrEqual(t, len(ids), 3, "fixture must have at least 3 issues")

	fpID, ignoredID, validID := ids[0], ids[1], ids[2]

	_, err := rm.SetFeedback(ctx, fpID, db.StatusFalsePositive)
	require.NoError(t, err)
	_, err = rm.SetFeedback(ctx, ignoredID, db.StatusIgnored)
	require.NoError(t, err)
	_, err = rm.SetFeedback(ctx, validID, db.StatusValid)
	require.NoError(t, err)

	// Snapshot pre-archive content of FP issue to verify nothing else changes.
	fpBefore, err := rm.IssueByID(ctx, fpID)
	require.NoError(t, err)

	count, err := rm.ArchiveProjectAcceptedRisks(ctx, pr.ID)
	require.NoError(t, err)
	assert.Equal(t, 2, count, "FP and Ignored should be archived; Valid untouched")
	// Keep the Valid verdict clearly before the archive and the archive clearly
	// before anything the subtests do, so each subtest can run on its own.
	backdateArchive(t, dbc, pr.ID)
	setIssueProcessedAt(t, dbc, validID, time.Now().Add(-time.Hour))

	t.Run("FP and Ignored have ArchivedAt set", func(t *testing.T) {
		fp, err := rm.IssueByID(ctx, fpID)
		require.NoError(t, err)
		require.NotNil(t, fp.ArchivedAt)
		assert.Equal(t, db.StatusFalsePositive, fp.StatusID, "original status preserved")

		ig, err := rm.IssueByID(ctx, ignoredID)
		require.NoError(t, err)
		require.NotNil(t, ig.ArchivedAt)
		assert.Equal(t, db.StatusIgnored, ig.StatusID, "original status preserved")
	})

	t.Run("Valid issue untouched", func(t *testing.T) {
		v, err := rm.IssueByID(ctx, validID)
		require.NoError(t, err)
		assert.Nil(t, v.ArchivedAt)
		assert.Equal(t, db.StatusValid, v.StatusID)
	})

	t.Run("content fields untouched", func(t *testing.T) {
		fp, err := rm.IssueByID(ctx, fpID)
		require.NoError(t, err)
		assert.Equal(t, fpBefore.Title, fp.Title)
		assert.Equal(t, fpBefore.Severity, fp.Severity)
		assert.Equal(t, fpBefore.Description, fp.Description)
		assert.Equal(t, fpBefore.Content, fp.Content)
	})

	t.Run("second call is idempotent", func(t *testing.T) {
		count2, err := rm.ArchiveProjectAcceptedRisks(ctx, pr.ID)
		require.NoError(t, err)
		assert.Equal(t, 0, count2, "no rows match archivedAt IS NULL after first archive")
	})

	t.Run("ListVerdictIssuesByProject skips archived risks and older Valid unless rebuilding", func(t *testing.T) {
		got, truncated, err := rm.ListVerdictIssuesByProject(ctx, pr.ID, false)
		require.NoError(t, err)
		assert.False(t, truncated)
		assert.Empty(t, got, "archived FP/Ignored and the Valid verdict set before the archive must not appear")

		got, truncated, err = rm.ListVerdictIssuesByProject(ctx, pr.ID, true)
		require.NoError(t, err)
		assert.False(t, truncated)
		assert.ElementsMatch(t, []int{fpID, ignoredID, validID}, got.IDs())
	})

	t.Run("a new verdict on an archived risk clears archivedAt and returns it to the export", func(t *testing.T) {
		setVerdict(t, rm, ignoredID, db.StatusValid)

		iss, err := rm.IssueByID(ctx, ignoredID)
		require.NoError(t, err)
		assert.Nil(t, iss.ArchivedAt)

		got, _, err := rm.ListVerdictIssuesByProject(ctx, pr.ID, false)
		require.NoError(t, err)
		assert.Equal(t, []int{ignoredID}, got.IDs())
	})
}

// setIssueProcessedAt moves the moment an issue's verdict was set, so "after
// the last archive" can be asserted without sleeping between fixture steps.
func setIssueProcessedAt(t *testing.T, dbc db.DB, issueID int, processedAt time.Time) {
	t.Helper()
	_, err := dbc.ExecContext(t.Context(), `UPDATE issues SET "processedAt" = ? WHERE "issueId" = ?`, processedAt, issueID)
	require.NoError(t, err)
}

// backdateArchive moves the project's archive half an hour into the past, so
// verdicts set by the test after it stay after it whatever the skew between
// the Go and the database clocks.
func backdateArchive(t *testing.T, dbc db.DB, projectID int) {
	t.Helper()
	_, err := dbc.ExecContext(t.Context(), `
		UPDATE issues SET "archivedAt" = "archivedAt" - interval '30 minutes'
		WHERE "reviewId" IN (SELECT "reviewId" FROM reviews WHERE "projectId" = ?) AND "archivedAt" IS NOT NULL
	`, projectID)
	require.NoError(t, err)
}

func setVerdict(t *testing.T, rm *ReviewManager, issueID, statusID int) {
	t.Helper()
	_, err := rm.SetFeedback(t.Context(), issueID, statusID)
	require.NoError(t, err)
}

func TestDBReviewManager_ListVerdictIssuesByProject(t *testing.T) {
	rm, dbc := newTestReviewManager(t)
	ensureIssueStatuses(t, dbc)
	pr, prCl := createTestProject(t, dbc)
	t.Cleanup(prCl)
	ctx := t.Context()

	old := createTestReview(t, rm, pr)
	cleanupReview(t, dbc, old)
	oldIDs := collectIssueIDs(old)
	fpID, ignoredID, validID := oldIDs[0], oldIDs[1], oldIDs[2]
	setVerdict(t, rm, fpID, db.StatusFalsePositive)
	setVerdict(t, rm, ignoredID, db.StatusIgnored)
	setVerdict(t, rm, validID, db.StatusValid)
	for _, id := range oldIDs {
		setIssueProcessedAt(t, dbc, id, time.Now().Add(-time.Hour))
	}

	// A review nobody processed yet: its issues carry no verdict.
	pending := createTestReview(t, rm, pr)
	cleanupReview(t, dbc, pending)

	t.Run("returns Valid, False positive and Ignored, newest first, with the review joined", func(t *testing.T) {
		got, truncated, err := rm.ListVerdictIssuesByProject(ctx, pr.ID, false)
		require.NoError(t, err)
		assert.False(t, truncated)
		assert.ElementsMatch(t, []int{fpID, ignoredID, validID}, got.IDs())
		for i := 1; i < len(got); i++ {
			assert.Greater(t, got[i-1].ID, got[i].ID, "newest first")
		}
		for _, iss := range got {
			require.NotNil(t, iss.Review)
			assert.Equal(t, old.Title, iss.Review.Title)
		}
	})

	archived, err := rm.ArchiveProjectAcceptedRisks(ctx, pr.ID)
	require.NoError(t, err)
	require.Equal(t, 2, archived)
	backdateArchive(t, dbc, pr.ID)

	fresh := createTestReview(t, rm, pr)
	cleanupReview(t, dbc, fresh)
	freshIDs := collectIssueIDs(fresh)
	freshValidID, freshIgnoredID := freshIDs[0], freshIDs[1]
	setVerdict(t, rm, freshValidID, db.StatusValid)
	setVerdict(t, rm, freshIgnoredID, db.StatusIgnored)
	// Verdicts set after the archive on issues reviewed before it: the risk is
	// not archived and the Valid verdict is newer than the archive, so neither
	// has been seen by the current instructions.
	lateFPID, lateValidID := collectIssueIDs(pending)[0], collectIssueIDs(pending)[1]
	setVerdict(t, rm, lateFPID, db.StatusFalsePositive)
	setVerdict(t, rm, lateValidID, db.StatusValid)

	t.Run("after an archive only new verdicts remain", func(t *testing.T) {
		got, truncated, err := rm.ListVerdictIssuesByProject(ctx, pr.ID, false)
		require.NoError(t, err)
		assert.False(t, truncated)
		assert.ElementsMatch(t, []int{freshValidID, freshIgnoredID, lateFPID, lateValidID}, got.IDs())
	})

	t.Run("rebuild returns archived risks and older Valid too", func(t *testing.T) {
		got, truncated, err := rm.ListVerdictIssuesByProject(ctx, pr.ID, true)
		require.NoError(t, err)
		assert.False(t, truncated)
		assert.ElementsMatch(t, []int{fpID, ignoredID, validID, freshValidID, freshIgnoredID, lateFPID, lateValidID}, got.IDs())
	})

	t.Run("cap keeps the newest issues", func(t *testing.T) {
		bulk := &Review{
			Review:      db.Review{Title: "Bulk", CreatedAt: time.Now()},
			ReviewFiles: ReviewFiles{{ReviewFile: db.ReviewFile{ReviewType: ReviewTypeCode, Summary: "s"}}},
		}
		for i := range ProjectInstructionsIssueLimit + 1 {
			bulk.ReviewFiles[0].Issues = append(bulk.ReviewFiles[0].Issues, Issue{db.Issue{
				Title: "bulk", Severity: SeverityLow, IssueType: "bulk", Description: "d", Content: "c", File: "f.go", Lines: strconv.Itoa(i),
			}})
		}
		bulk, err := rm.CreateReview(ctx, pr, bulk)
		require.NoError(t, err)
		cleanupReview(t, dbc, bulk)
		_, err = dbc.ExecContext(ctx, `UPDATE issues SET "statusId" = ? WHERE "reviewId" = ?`, db.StatusIgnored, bulk.ID)
		require.NoError(t, err)
		bulkIDs := collectIssueIDs(bulk)

		got, truncated, err := rm.ListVerdictIssuesByProject(ctx, pr.ID, true)
		require.NoError(t, err)
		assert.True(t, truncated)
		assert.Len(t, got, ProjectInstructionsIssueLimit)
		ids := got.IDs()
		assert.Contains(t, ids, slices.Max(bulkIDs), "the newest issue survives the cap")
		assert.NotContains(t, ids, slices.Min(bulkIDs), "the oldest bulk issue is dropped")
		assert.NotContains(t, ids, fpID, "older verdicts are dropped before newer ones")
	})
}
