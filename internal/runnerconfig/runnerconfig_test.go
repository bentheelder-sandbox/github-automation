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

package runnerconfig

import (
	"bytes"
	"strings"
	"testing"
)

func TestParse(t *testing.T) {
	repos, err := Parse([]byte(`{
		"test-repo": {"branches": "main,release-*,!release-1.0"},
		"auto-repo": {"branches": "main", "default_branch": "trunk", "auto_merge": true, "merge_method": "REBASE"}
	}`), "automation-runner")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	got := repos["test-repo"]
	if got.Branches != "main,release-*,!release-1.0" || got.DefaultBranch != "main" || got.AutoMerge || got.MergeMethod != "SQUASH" {
		t.Fatalf("unexpected test-repo defaults: %+v", got)
	}
	if names := SortedRepos(repos); strings.Join(names, ",") != "auto-repo,test-repo" {
		t.Fatalf("unexpected sorted repos: %v", names)
	}

	empty, err := Parse([]byte(`{}`), "automation-runner")
	if err != nil || len(empty) != 0 {
		t.Fatalf("expected empty object to succeed, got %v err=%v", empty, err)
	}

	invalid := []struct {
		name string
		raw  string
	}{
		{"null root", `null`},
		{"array root", `[]`},
		{"trailing token", `{} {}`},
		{"null entry", `{"r": null}`},
		{"unknown field", `{"r": {"branches": "main", "extra": 1}}`},
		{"missing branches", `{"r": {}}`},
		{"blank branches", `{"r": {"branches": "   "}}`},
		{"newline branches", `{"r": {"branches": "main\n"}}`},
		{"invalid branch glob", `{"r": {"branches": "[unclosed"}}`},
		{"exclude-only branches", `{"r": {"branches": "!release-1.0"}}`},
		{"empty branch element", `{"r": {"branches": "main,"}}`},
		{"empty default_branch", `{"r": {"branches": "main", "default_branch": ""}}`},
		{"whitespace default_branch", `{"r": {"branches": "main", "default_branch": "main branch"}}`},
		{"invalid merge_method", `{"r": {"branches": "main", "merge_method": "FAST"}}`},
		{"empty merge_method", `{"r": {"branches": "main", "merge_method": ""}}`},
		{"self repo", `{"automation-runner": {"branches": "main"}}`},
		{"self repo mixed case", `{"Automation-Runner": {"branches": "main"}}`},
		{"github-admin", `{"github-admin": {"branches": "main"}}`},
		{"github-admin mixed case", `{"GitHub-Admin": {"branches": "main"}}`},
		{"github-automation", `{"github-automation": {"branches": "main"}}`},
		{"dot repo", `{".": {"branches": "main"}}`},
		{"dotdot repo", `{"..": {"branches": "main"}}`},
		{"newline repo", `{"r\n": {"branches": "main"}}`},
		{"slash repo", `{"o/r": {"branches": "main"}}`},
		{"duplicate repo", `{"r": {"branches": "main"}, "r": {"branches": "main"}}`},
		{"case-conflicting repo", `{"Repo": {"branches": "main"}, "repo": {"branches": "main"}}`},
		{"duplicate inner key", `{"r": {"branches": "main", "branches": "release-*"}}`},
		{"case-folded inner key", `{"r": {"Branches": "main"}}`},
		{"shadowed case-folded inner key", `{"r": {"branches": "main", "BRANCHES": "release-*"}}`},
		{"explicit null default_branch", `{"r": {"branches": "main", "default_branch": null}}`},
		{"explicit null auto_merge", `{"r": {"branches": "main", "auto_merge": null}}`},
		{"explicit null merge_method", `{"r": {"branches": "main", "merge_method": null}}`},
		{"default_branch with refs prefix", `{"r": {"branches": "main", "default_branch": "refs/heads/main"}}`},
		{"escape control char in branches", "{\"r\": {\"branches\": \"main\\u001b\"}}"},
		{"del control char in branches", "{\"r\": {\"branches\": \"main\\u007f\"}}"},
		{"bidi override in branches", "{\"r\": {\"branches\": \"main\\u202e\"}}"},
		{"nested object field", `{"r": {"branches": {}}}`},
	}
	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := Parse([]byte(tc.raw), "automation-runner"); err == nil {
				t.Fatalf("expected error for %s", tc.name)
			}
		})
	}
}

func TestResolve(t *testing.T) {
	repos, err := Parse([]byte(`{"test-repo": {"branches": "main"}}`), "automation-runner")
	if err != nil {
		t.Fatal(err)
	}
	sha := strings.Repeat("a", 40)

	valid := []struct {
		name      string
		in        DispatchInput
		owners    bool
		mq        bool
		key       string
		wantPairs string
	}{
		{"reconcile", DispatchInput{Mode: "reconcile", Repo: "test-repo", HeadSHA: sha}, true, true, "test-repo-" + sha, "run_owners=true"},
		{"merge-queue sha", DispatchInput{Mode: "merge-queue", Repo: "test-repo", HeadSHA: sha}, false, true, "test-repo-" + sha, "run_merge_queue=true"},
		{"merge-queue comment", DispatchInput{Mode: "merge-queue", Repo: "test-repo", PR: "12", CommentID: "99"}, false, true, "test-repo-pr-12", "comment_id=99"},
		{"merge-group", DispatchInput{Mode: "merge-group", Repo: "test-repo", BaseRef: "refs/heads/main", MergeGroupHead: sha}, true, false, "test-repo-mg-" + sha, "base_ref=refs/heads/main"},
		{"sweep", DispatchInput{Mode: "sweep", Repo: "test-repo"}, true, true, "test-repo-sweep", "concurrency_key=test-repo-sweep"},
	}
	for _, tc := range valid {
		t.Run(tc.name, func(t *testing.T) {
			res, err := Resolve(repos, "automation-runner", tc.in)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if res.RunOwners != tc.owners || res.RunMergeQueue != tc.mq || res.ConcurrencyKey != tc.key {
				t.Fatalf("unexpected resolved dispatch: %+v", res)
			}
			var buf bytes.Buffer
			if err := WriteGitHubOutput(&buf, res.OutputPairs()); err != nil {
				t.Fatalf("WriteGitHubOutput failed: %v", err)
			}
			if !strings.Contains(buf.String(), tc.wantPairs+"\n") {
				t.Fatalf("expected %q in output:\n%s", tc.wantPairs, buf.String())
			}
		})
	}

	invalid := []DispatchInput{
		{Mode: "reconcile", Repo: "other", HeadSHA: sha},
		{Mode: "reconcile", Repo: "Test-Repo", HeadSHA: sha},
		{Mode: "reconcile", Repo: "test-repo", HeadSHA: strings.Repeat("A", 40)},
		{Mode: "reconcile", Repo: "test-repo", HeadSHA: sha, PR: "1"},
		{Mode: "merge-queue", Repo: "test-repo"},
		{Mode: "merge-queue", Repo: "test-repo", PR: "12"},
		{Mode: "merge-queue", Repo: "test-repo", PR: "12", CommentID: "09"},
		{Mode: "merge-queue", Repo: "test-repo", PR: "12", CommentID: "99", HeadSHA: sha},
		{Mode: "merge-group", Repo: "test-repo", BaseRef: "/main", MergeGroupHead: sha},
		{Mode: "merge-group", Repo: "test-repo", BaseRef: "refs/heads/./main", MergeGroupHead: sha},
		{Mode: "merge-group", Repo: "test-repo", BaseRef: "refs/heads/main..x", MergeGroupHead: sha},
		{Mode: "merge-group", Repo: "test-repo", BaseRef: "refs/heads/main.lock", MergeGroupHead: sha},
		{Mode: "merge-group", Repo: "test-repo", BaseRef: "refs/heads/main"},
		{Mode: "sweep", Repo: "test-repo", HeadSHA: sha},
		{Mode: "unknown", Repo: "test-repo"},
	}
	for i, in := range invalid {
		if _, err := Resolve(repos, "automation-runner", in); err == nil {
			t.Errorf("case %d (%+v): expected error", i, in)
		}
	}
}

func TestValidateSince(t *testing.T) {
	for _, ok := range []string{"0s", "1s", "45m", "24h", "1440m", "86400s"} {
		if err := ValidateSince(ok); err != nil {
			t.Errorf("ValidateSince(%q) unexpected error: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "0", "0m", "00s", "-1s", "25h", "1441m", "86401s", "99999999999999999999999s", "1d", "45m\n"} {
		if err := ValidateSince(bad); err == nil {
			t.Errorf("ValidateSince(%q): expected error", bad)
		}
	}
}
