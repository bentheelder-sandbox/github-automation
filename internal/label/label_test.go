// Copyright 2026 The Agent Substrate Authors
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package label

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	gh "github.com/agent-substrate/github-automation/internal/github"
)

type fakeClient struct {
	ownersFiles map[string][]byte
	repoLabels  []gh.Label
	issues      map[int]*gh.Issue
	prs         map[int]*gh.PullRequest
	added       [][]string
	removed     []string
}

func (f *fakeClient) GetBranchHeadSHA(_ context.Context, _, _, _ string) (string, error) {
	return "1111111111111111111111111111111111111111", nil
}

func (f *fakeClient) ListTree(_ context.Context, _, _, _ string) ([]gh.TreeEntry, bool, error) {
	entries := make([]gh.TreeEntry, 0, len(f.ownersFiles))
	for p := range f.ownersFiles {
		entries = append(entries, gh.TreeEntry{Path: p, Type: "blob", Mode: "100644"})
	}
	return entries, false, nil
}

func (f *fakeClient) GetFileRaw(_ context.Context, _, _, _, filePath string) ([]byte, error) {
	b, ok := f.ownersFiles[filePath]
	if !ok {
		return nil, fmt.Errorf("missing %s", filePath)
	}
	return b, nil
}

func (f *fakeClient) ListRepoLabels(_ context.Context, _, _ string) ([]gh.Label, error) {
	return f.repoLabels, nil
}

func (f *fakeClient) GetIssue(_ context.Context, _, _ string, number int) (*gh.Issue, error) {
	iss, ok := f.issues[number]
	if !ok {
		return nil, fmt.Errorf("issue #%d not found", number)
	}
	return iss, nil
}

func (f *fakeClient) GetPullRequest(_ context.Context, _, _ string, number int) (*gh.PullRequest, error) {
	pr, ok := f.prs[number]
	if !ok {
		return nil, fmt.Errorf("PR #%d not found", number)
	}
	return pr, nil
}

func (f *fakeClient) AddLabels(_ context.Context, _, _ string, _ int, labels []string) error {
	f.added = append(f.added, append([]string(nil), labels...))
	return nil
}

func (f *fakeClient) RemoveLabel(_ context.Context, _, _ string, _ int, name string) error {
	f.removed = append(f.removed, name)
	return nil
}

func (f *fakeClient) ListTreeNonRecursive(_ context.Context, _, _, _ string) ([]gh.TreeEntry, bool, error) {
	return nil, false, nil
}

func (f *fakeClient) IsNotFound(_ error) bool {
	return false
}

func TestParseCommands(t *testing.T) {
	body := strings.Join([]string{
		"Some prose mentioning /label foo inline is ignored.",
		"> /label quoted-ignored",
		"```",
		"/label fenced-ignored",
		"```",
		"<!-- /label html-comment-ignored -->",
		"/label area/network",
		"/LABEL good first issue",
		"/remove-label prio/P2",
		"/label",
		"/labeling bad",
		"/remove-label",
		"/label dup-label",
		"/remove-label DUP-LABEL",
	}, "\n")

	got := ParseCommands(body)
	want := []Command{
		{Kind: OpAdd, Label: "area/network"},
		{Kind: OpAdd, Label: "good first issue"},
		{Kind: OpRemove, Label: "prio/P2"},
		{Kind: OpRemove, Label: "DUP-LABEL"},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("ParseCommands got %+v, want %+v", got, want)
	}
}

func TestParseCommandsCap(t *testing.T) {
	var b strings.Builder
	for i := 0; i < 30; i++ {
		fmt.Fprintf(&b, "/label lbl-%d\n", i)
	}
	got := ParseCommands(b.String())
	if len(got) != maxCommands {
		t.Fatalf("expected %d capped commands, got %d", maxCommands, len(got))
	}
}

func TestParseHoldCommand(t *testing.T) {
	cases := []struct {
		name string
		body string
		want HoldAction
	}{
		{name: "empty", body: "just a comment", want: HoldNone},
		{name: "hold", body: "needs rebase\n/hold\n", want: HoldAdd},
		{name: "hold uppercase", body: "  /HOLD  ", want: HoldAdd},
		{name: "cancel", body: "/hold cancel", want: HoldCancel},
		{name: "cancel mixed case", body: "/Hold   CANCEL", want: HoldCancel},
		{name: "trailing text ignored", body: "/hold waiting on #123", want: HoldNone},
		{name: "cancel trailing text ignored", body: "/hold cancel now", want: HoldNone},
		{name: "quoted and fenced ignored", body: "> /hold\n```\n/hold cancel\n```\n<!-- /hold -->", want: HoldNone},
		{name: "ambiguous", body: "/hold\n/hold cancel", want: HoldAmbiguous},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ParseHoldCommand(tc.body); got != tc.want {
				t.Fatalf("ParseHoldCommand(%q) = %q, want %q", tc.body, got, tc.want)
			}
		})
	}
}

func testOwnersFiles() map[string][]byte {
	return map[string][]byte{
		"OWNERS":     []byte("approvers:\n  - rootapp\nreviewers:\n  - rootrev\nemeritus_approvers:\n  - oldapp\n"),
		"pkg/OWNERS": []byte("approvers:\n  - areaapp\nreviewers:\n  - arearev\n"),
	}
}

func testRepoLabels() []gh.Label {
	return []gh.Label{
		{Name: "area/microVM"},
		{Name: "good first issue"},
		{Name: "kind/bug"},
		{Name: "ready-for-pr"},
		{Name: "DO NOT MERGE"},
		{Name: "needs-dco"},
		{Name: "milestone-ack"},
		{Name: "skip-issue-check"},
		{Name: "root-only-label"},
	}
}

func TestRunLabelAuthorizationAndTiers(t *testing.T) {
	t.Run("reviewer applies normal labels and is denied ready-for-pr and denied labels", func(t *testing.T) {
		fc := &fakeClient{
			ownersFiles: testOwnersFiles(),
			repoLabels:  testRepoLabels(),
			issues: map[int]*gh.Issue{
				10: {Number: 10, State: "open", Labels: []gh.Label{{Name: "kind/bug"}}},
			},
		}
		res, err := Run(context.Background(), fc, Options{
			Owner:                     "o",
			Repo:                      "r",
			IssueNumber:               10,
			CommentAuthor:             "arearev",
			CommentAuthorAssociation:  "COLLABORATOR",
			RequireTrustedAssociation: true,
			CommentBody: strings.Join([]string{
				"/label area/microvm",
				"/label good first issue",
				"/remove-label kind/bug",
				"/label ready-for-pr",
				"/label DO NOT MERGE",
				"/label needs-dco",
				"/label skip-issue-check",
				"/label nonexistent",
			}, "\n"),
		})
		if err != nil {
			t.Fatalf("Run error: %v", err)
		}
		if !res.Authorized {
			t.Fatal("expected authorized")
		}
		if !slices.Equal(res.Added, []string{"area/microVM", "good first issue"}) {
			t.Fatalf("unexpected Added: %v", res.Added)
		}
		if !slices.Equal(res.Removed, []string{"kind/bug"}) {
			t.Fatalf("unexpected Removed: %v", res.Removed)
		}
		if !slices.Equal(res.Denied, []string{"ready-for-pr", "DO NOT MERGE", "needs-dco", "skip-issue-check"}) {
			t.Fatalf("unexpected Denied: %v", res.Denied)
		}
		if !slices.Equal(res.Unknown, []string{"nonexistent"}) {
			t.Fatalf("unexpected Unknown: %v", res.Unknown)
		}
		if len(fc.added) != 1 || !slices.Equal(fc.added[0], []string{"area/microVM", "good first issue"}) {
			t.Fatalf("unexpected API added calls: %v", fc.added)
		}
		if !slices.Equal(fc.removed, []string{"kind/bug"}) {
			t.Fatalf("unexpected API removed calls: %v", fc.removed)
		}
	})

	t.Run("area approver can apply ready-for-pr but not root-only or denied labels", func(t *testing.T) {
		fc := &fakeClient{
			ownersFiles: testOwnersFiles(),
			repoLabels:  testRepoLabels(),
			issues:      map[int]*gh.Issue{11: {Number: 11, State: "open"}},
		}
		res, err := Run(context.Background(), fc, Options{
			Owner:                     "o",
			Repo:                      "r",
			IssueNumber:               11,
			CommentAuthor:             "areaapp",
			CommentAuthorAssociation:  "MEMBER",
			RequireTrustedAssociation: true,
			RootOwnerLabels:           []string{"root-only-label"},
			CommentBody:               "/label ready-for-pr\n/label root-only-label\n/label DO NOT MERGE",
		})
		if err != nil {
			t.Fatalf("Run error: %v", err)
		}
		if !slices.Equal(res.Added, []string{"ready-for-pr"}) {
			t.Fatalf("unexpected Added: %v", res.Added)
		}
		if !slices.Equal(res.Denied, []string{"root-only-label", "DO NOT MERGE"}) {
			t.Fatalf("unexpected Denied: %v", res.Denied)
		}
	})

	t.Run("root approver can apply root-only label", func(t *testing.T) {
		fc := &fakeClient{
			ownersFiles: testOwnersFiles(),
			repoLabels:  testRepoLabels(),
			issues:      map[int]*gh.Issue{12: {Number: 12, State: "open"}},
		}
		res, err := Run(context.Background(), fc, Options{
			Owner:                     "o",
			Repo:                      "r",
			IssueNumber:               12,
			CommentAuthor:             "rootapp",
			CommentAuthorAssociation:  "OWNER",
			RequireTrustedAssociation: true,
			RootOwnerLabels:           []string{"root-only-label"},
			CommentBody:               "/label root-only-label",
		})
		if err != nil {
			t.Fatalf("Run error: %v", err)
		}
		if !slices.Equal(res.Added, []string{"root-only-label"}) {
			t.Fatalf("unexpected Added: %v", res.Added)
		}
	})

	t.Run("untrusted association, emeritus, outsider, and bots are rejected", func(t *testing.T) {
		cases := []struct {
			author string
			uType  string
			assoc  string
		}{
			{author: "rootapp", assoc: "CONTRIBUTOR"},
			{author: "oldapp", assoc: "MEMBER"},
			{author: "outsider", assoc: "MEMBER"},
			{author: "dependabot[bot]", uType: "Bot", assoc: "MEMBER"},
		}
		for _, tc := range cases {
			fc := &fakeClient{
				ownersFiles: testOwnersFiles(),
				repoLabels:  testRepoLabels(),
				issues:      map[int]*gh.Issue{13: {Number: 13, State: "open"}},
			}
			res, err := Run(context.Background(), fc, Options{
				Owner:                     "o",
				Repo:                      "r",
				IssueNumber:               13,
				CommentAuthor:             tc.author,
				CommentAuthorType:         tc.uType,
				CommentAuthorAssociation:  tc.assoc,
				RequireTrustedAssociation: true,
				CommentBody:               "/label kind/bug",
			})
			if err != nil {
				t.Fatalf("author=%s err=%v", tc.author, err)
			}
			if res.Authorized || len(fc.added) != 0 || len(fc.removed) != 0 {
				t.Fatalf("author=%s assoc=%s should not mutate: res=%+v", tc.author, tc.assoc, res)
			}
		}
	})

	t.Run("idempotent add and remove skip unnecessary API calls", func(t *testing.T) {
		fc := &fakeClient{
			ownersFiles: testOwnersFiles(),
			repoLabels:  testRepoLabels(),
			issues:      map[int]*gh.Issue{14: {Number: 14, State: "open", Labels: []gh.Label{{Name: "kind/bug"}}}},
		}
		res, err := Run(context.Background(), fc, Options{
			Owner:                     "o",
			Repo:                      "r",
			IssueNumber:               14,
			CommentAuthor:             "rootapp",
			CommentAuthorAssociation:  "MEMBER",
			RequireTrustedAssociation: true,
			CommentBody:               "/label kind/bug\n/remove-label area/microVM",
		})
		if err != nil {
			t.Fatalf("Run error: %v", err)
		}
		if len(res.Added) != 0 || len(res.Removed) != 0 || len(fc.added) != 0 || len(fc.removed) != 0 {
			t.Fatalf("expected idempotent no-op, got res=%+v added=%v removed=%v", res, fc.added, fc.removed)
		}
	})
}

func TestRunHold(t *testing.T) {
	headSHA := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

	t.Run("area approver can hold and cancel hold", func(t *testing.T) {
		fc := &fakeClient{
			ownersFiles: testOwnersFiles(),
			prs: map[int]*gh.PullRequest{
				7: {Number: 7, State: "open", Head: gh.PullRequestRef{SHA: headSHA}},
			},
		}
		res, err := RunHold(context.Background(), fc, HoldOptions{
			Owner:                     "o",
			Repo:                      "r",
			PRNumber:                  7,
			CommentAuthor:             "areaapp",
			CommentAuthorAssociation:  "COLLABORATOR",
			RequireTrustedAssociation: true,
			CommentBody:               "/hold",
		})
		if err != nil {
			t.Fatalf("RunHold error: %v", err)
		}
		if !res.Authorized || !res.Changed || res.HeadSHA != headSHA {
			t.Fatalf("unexpected hold result: %+v", res)
		}
		if len(fc.added) != 1 || !slices.Equal(fc.added[0], []string{"DO NOT MERGE"}) {
			t.Fatalf("unexpected added labels: %v", fc.added)
		}

		// now mark held and cancel
		fc.prs[7].Labels = []gh.Label{{Name: "DO NOT MERGE"}}
		res, err = RunHold(context.Background(), fc, HoldOptions{
			Owner:                     "o",
			Repo:                      "r",
			PRNumber:                  7,
			CommentAuthor:             "areaapp",
			CommentAuthorAssociation:  "COLLABORATOR",
			RequireTrustedAssociation: true,
			CommentBody:               "/hold cancel",
		})
		if err != nil {
			t.Fatalf("RunHold cancel error: %v", err)
		}
		if !res.Authorized || !res.Changed || res.HeadSHA != headSHA {
			t.Fatalf("unexpected cancel result: %+v", res)
		}
		if !slices.Equal(fc.removed, []string{"DO NOT MERGE"}) {
			t.Fatalf("unexpected removed labels: %v", fc.removed)
		}
	})

	t.Run("reviewer-only cannot hold or unhold", func(t *testing.T) {
		fc := &fakeClient{
			ownersFiles: testOwnersFiles(),
			prs: map[int]*gh.PullRequest{
				8: {Number: 8, State: "open", Head: gh.PullRequestRef{SHA: headSHA}},
			},
		}
		res, err := RunHold(context.Background(), fc, HoldOptions{
			Owner:                     "o",
			Repo:                      "r",
			PRNumber:                  8,
			CommentAuthor:             "rootrev",
			CommentAuthorAssociation:  "MEMBER",
			RequireTrustedAssociation: true,
			CommentBody:               "/hold",
		})
		if err != nil {
			t.Fatalf("RunHold error: %v", err)
		}
		if res.Authorized || res.Changed || len(fc.added) != 0 {
			t.Fatalf("expected reviewer to be rejected: %+v", res)
		}
	})

	t.Run("already held, not held, closed PR, ambiguous, untrusted association are no-ops", func(t *testing.T) {
		cases := []struct {
			name  string
			pr    *gh.PullRequest
			assoc string
			body  string
		}{
			{name: "already held", pr: &gh.PullRequest{Number: 9, State: "open", Head: gh.PullRequestRef{SHA: headSHA}, Labels: []gh.Label{{Name: "DO NOT MERGE"}}}, assoc: "MEMBER", body: "/hold"},
			{name: "not held cancel", pr: &gh.PullRequest{Number: 9, State: "open", Head: gh.PullRequestRef{SHA: headSHA}}, assoc: "MEMBER", body: "/hold cancel"},
			{name: "closed PR", pr: &gh.PullRequest{Number: 9, State: "closed", Head: gh.PullRequestRef{SHA: headSHA}}, assoc: "MEMBER", body: "/hold"},
			{name: "ambiguous", pr: &gh.PullRequest{Number: 9, State: "open", Head: gh.PullRequestRef{SHA: headSHA}}, assoc: "MEMBER", body: "/hold\n/hold cancel"},
			{name: "untrusted assoc", pr: &gh.PullRequest{Number: 9, State: "open", Head: gh.PullRequestRef{SHA: headSHA}}, assoc: "CONTRIBUTOR", body: "/hold"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				fc := &fakeClient{
					ownersFiles: testOwnersFiles(),
					prs:         map[int]*gh.PullRequest{9: tc.pr},
				}
				res, err := RunHold(context.Background(), fc, HoldOptions{
					Owner:                     "o",
					Repo:                      "r",
					PRNumber:                  9,
					CommentAuthor:             "rootapp",
					CommentAuthorAssociation:  tc.assoc,
					RequireTrustedAssociation: true,
					CommentBody:               tc.body,
				})
				if err != nil {
					t.Fatalf("RunHold error: %v", err)
				}
				if res.Changed || len(fc.added) != 0 || len(fc.removed) != 0 {
					t.Fatalf("expected no-op, got res=%+v added=%v removed=%v", res, fc.added, fc.removed)
				}
			})
		}
	})
}
