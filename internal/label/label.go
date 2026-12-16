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

// Package label handles /label, /remove-label, /hold, and /hold cancel slash commands
package label

import (
	"context"
	"errors"
	"fmt"
	"strings"

	gh "github.com/agent-substrate/github-automation/internal/github"
	"github.com/agent-substrate/github-automation/internal/markdown"
	"github.com/agent-substrate/github-automation/internal/owners"
)

const (
	DefaultBranch    = "main"
	DefaultHoldLabel = "DO NOT MERGE"
	maxCommands      = 20
)

// DefaultDeniedLabels lists labels that /label and /remove-label refuse by default.
// DO NOT MERGE uses /hold and /hold cancel so owners-check and merge-queue reconcile immediately.
var DefaultDeniedLabels = []string{
	"DO NOT MERGE",
	"needs-dco",
	"milestone-ack",
	"skip-issue-check",
}

// DefaultApproverLabels lists labels that require an OWNERS approver (not reviewer-only).
var DefaultApproverLabels = []string{
	"ready-for-pr",
}

// OpKind identifies whether a command adds or removes a label.
type OpKind string

const (
	OpAdd    OpKind = "add"
	OpRemove OpKind = "remove"
)

// Command is one parsed /label or /remove-label directive.
type Command struct {
	Kind  OpKind
	Label string
}

// HoldAction identifies the parsed /hold directive on a pull request.
type HoldAction string

const (
	HoldNone      HoldAction = ""
	HoldAdd       HoldAction = "hold"
	HoldCancel    HoldAction = "cancel"
	HoldAmbiguous HoldAction = "ambiguous"
)

// Client is the subset of GitHub API calls used by label and hold commands.
type Client interface {
	owners.RepoReader
	GetIssue(ctx context.Context, owner, repo string, number int) (*gh.Issue, error)
	ListRepoLabels(ctx context.Context, owner, repo string) ([]gh.Label, error)
	AddLabels(ctx context.Context, owner, repo string, number int, labels []string) error
	RemoveLabel(ctx context.Context, owner, repo string, number int, name string) error
}

// HoldClient is the subset of GitHub API calls used by /hold and /hold cancel.
type HoldClient interface {
	owners.RepoReader
	GetPullRequest(ctx context.Context, owner, repo string, number int) (*gh.PullRequest, error)
	AddLabels(ctx context.Context, owner, repo string, number int, labels []string) error
	RemoveLabel(ctx context.Context, owner, repo string, number int, name string) error
}

// IsTrustedAssociation reports whether a GitHub author_association represents
// an org owner, org member, or repository collaborator (including Read access).
func IsTrustedAssociation(assoc string) bool {
	switch strings.ToUpper(strings.TrimSpace(assoc)) {
	case "OWNER", "MEMBER", "COLLABORATOR":
		return true
	default:
		return false
	}
}

func isBotAuthor(login, userType string) bool {
	return strings.EqualFold(userType, "Bot") || strings.HasSuffix(strings.ToLower(login), "[bot]")
}

// ParseCommands extracts /label and /remove-label directives from a comment body.
// Lines inside fenced code blocks, HTML comments, or markdown blockquotes are ignored.
// One label per line is parsed as the trimmed remainder after the command prefix so
// labels with spaces (such as "good first issue") work without quoting.
func ParseCommands(body string) []Command {
	cleaned := markdown.StripFencesAndComments(body)
	var cmds []Command
	for _, rawLine := range strings.Split(cleaned, "\n") {
		if len(cmds) >= maxCommands {
			break
		}
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, ">") {
			continue
		}
		cmd, ok := parseLabelLine(line)
		if !ok {
			continue
		}
		cmds = append(cmds, cmd)
	}
	return dedupeCommands(cmds)
}

func parseLabelLine(line string) (Command, bool) {
	lower := strings.ToLower(line)
	var (
		kind OpKind
		rest string
	)
	switch {
	case strings.HasPrefix(lower, "/label"):
		after := line[len("/label"):]
		if len(after) == 0 || (after[0] != ' ' && after[0] != '\t') {
			return Command{}, false
		}
		kind = OpAdd
		rest = strings.TrimSpace(after)
	case strings.HasPrefix(lower, "/remove-label"):
		after := line[len("/remove-label"):]
		if len(after) == 0 || (after[0] != ' ' && after[0] != '\t') {
			return Command{}, false
		}
		kind = OpRemove
		rest = strings.TrimSpace(after)
	default:
		return Command{}, false
	}
	if rest == "" {
		return Command{}, false
	}
	return Command{Kind: kind, Label: rest}, true
}

// dedupeCommands keeps the last action per case-insensitive label name while preserving order of first appearance.
func dedupeCommands(cmds []Command) []Command {
	if len(cmds) <= 1 {
		return cmds
	}
	idxByKey := make(map[string]int, len(cmds))
	out := make([]Command, 0, len(cmds))
	for _, c := range cmds {
		key := strings.ToLower(c.Label)
		if idx, ok := idxByKey[key]; ok {
			out[idx] = c
			continue
		}
		idxByKey[key] = len(out)
		out = append(out, c)
	}
	return out
}

// ParseHoldCommand extracts standalone /hold or /hold cancel directives from a comment body.
// Lines inside fenced code blocks, HTML comments, or markdown blockquotes are ignored.
// Lines with trailing arguments are ignored. If both /hold and /hold cancel appear,
// HoldAmbiguous is returned.
func ParseHoldCommand(body string) HoldAction {
	cleaned := markdown.StripFencesAndComments(body)
	var hasHold, hasCancel bool
	for _, rawLine := range strings.Split(cleaned, "\n") {
		line := strings.TrimSpace(rawLine)
		if strings.HasPrefix(line, ">") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		if !strings.EqualFold(fields[0], "/hold") {
			continue
		}
		switch len(fields) {
		case 1:
			hasHold = true
		case 2:
			if strings.EqualFold(fields[1], "cancel") {
				hasCancel = true
			}
		}
	}
	switch {
	case hasHold && hasCancel:
		return HoldAmbiguous
	case hasHold:
		return HoldAdd
	case hasCancel:
		return HoldCancel
	default:
		return HoldNone
	}
}

// Options configures /label and /remove-label execution on an issue or pull request.
type Options struct {
	Owner                     string
	Repo                      string
	IssueNumber               int
	CommentAuthor             string
	CommentAuthorType         string
	CommentAuthorAssociation  string
	RequireTrustedAssociation bool
	CommentBody               string
	DefaultBranch             string
	DeniedLabels              []string
	ApproverLabels            []string
	RootOwnerLabels           []string
	DryRun                    bool
}

// Result records what /label and /remove-label did.
type Result struct {
	Commands     []Command
	Authorized   bool
	Added        []string
	Removed      []string
	Denied       []string
	Unknown      []string
	SkippedCause string
}

// Run parses and executes authorized /label and /remove-label commands on an issue or PR.
func Run(ctx context.Context, client Client, opts Options) (*Result, error) {
	if opts.DefaultBranch == "" {
		opts.DefaultBranch = DefaultBranch
	}
	if opts.DeniedLabels == nil {
		opts.DeniedLabels = DefaultDeniedLabels
	}
	if opts.ApproverLabels == nil {
		opts.ApproverLabels = DefaultApproverLabels
	}
	cmds := ParseCommands(opts.CommentBody)
	if len(cmds) == 0 {
		return &Result{SkippedCause: "no /label commands found"}, nil
	}
	res := &Result{Commands: cmds}
	if isBotAuthor(opts.CommentAuthor, opts.CommentAuthorType) {
		res.SkippedCause = "bot comments are ignored"
		return res, nil
	}
	if strings.TrimSpace(opts.CommentAuthor) == "" {
		res.SkippedCause = "comment author is empty"
		return res, nil
	}
	if opts.RequireTrustedAssociation && !IsTrustedAssociation(opts.CommentAuthorAssociation) {
		res.SkippedCause = fmt.Sprintf("author_association %q is not an org member or collaborator", opts.CommentAuthorAssociation)
		return res, nil
	}

	_, tree, err := owners.LoadFromBranch(ctx, client, opts.Owner, opts.Repo, opts.DefaultBranch, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to load %q OWNERS: %w", opts.DefaultBranch, err)
	}
	if !tree.IsAnyMember(opts.CommentAuthor) {
		res.SkippedCause = fmt.Sprintf("%q is not in %s OWNERS", opts.CommentAuthor, opts.DefaultBranch)
		return res, nil
	}
	res.Authorized = true
	isApprover := tree.IsAnyApprover(opts.CommentAuthor)
	isRoot := tree.IsRootApprover(opts.CommentAuthor)

	repoLabels, err := client.ListRepoLabels(ctx, opts.Owner, opts.Repo)
	if err != nil {
		return nil, fmt.Errorf("failed to list labels for %s/%s: %w", opts.Owner, opts.Repo, err)
	}
	canonicalByLower := make(map[string]string, len(repoLabels))
	for _, l := range repoLabels {
		if l.Name != "" {
			canonicalByLower[strings.ToLower(l.Name)] = l.Name
		}
	}

	issue, err := client.GetIssue(ctx, opts.Owner, opts.Repo, opts.IssueNumber)
	if err != nil {
		return nil, fmt.Errorf("failed to get issue #%d: %w", opts.IssueNumber, err)
	}
	currentByLower := make(map[string]string, len(issue.Labels))
	for _, l := range issue.Labels {
		currentByLower[strings.ToLower(l.Name)] = l.Name
	}

	deniedSet := lowerSet(opts.DeniedLabels)
	approverSet := lowerSet(opts.ApproverLabels)
	rootSet := lowerSet(opts.RootOwnerLabels)

	var (
		toAdd    []string
		toRemove []string
	)
	for _, cmd := range cmds {
		key := strings.ToLower(cmd.Label)
		canonical, exists := canonicalByLower[key]
		if !exists {
			res.Unknown = append(res.Unknown, cmd.Label)
			continue
		}
		if _, denied := deniedSet[key]; denied {
			res.Denied = append(res.Denied, canonical)
			continue
		}
		if _, rootOnly := rootSet[key]; rootOnly {
			if !isRoot {
				res.Denied = append(res.Denied, canonical)
				continue
			}
		} else if _, appOnly := approverSet[key]; appOnly {
			if !isApprover {
				res.Denied = append(res.Denied, canonical)
				continue
			}
		}

		switch cmd.Kind {
		case OpAdd:
			if _, present := currentByLower[key]; !present {
				toAdd = append(toAdd, canonical)
			}
		case OpRemove:
			if curName, present := currentByLower[key]; present {
				toRemove = append(toRemove, curName)
			}
		}
	}

	var errs []error
	if len(toAdd) > 0 {
		if !opts.DryRun {
			if err := client.AddLabels(ctx, opts.Owner, opts.Repo, opts.IssueNumber, toAdd); err != nil {
				errs = append(errs, fmt.Errorf("failed to add labels %v on #%d: %w", toAdd, opts.IssueNumber, err))
			} else {
				res.Added = append(res.Added, toAdd...)
			}
		} else {
			res.Added = append(res.Added, toAdd...)
		}
	}
	for _, name := range toRemove {
		if !opts.DryRun {
			if err := client.RemoveLabel(ctx, opts.Owner, opts.Repo, opts.IssueNumber, name); err != nil {
				errs = append(errs, fmt.Errorf("failed to remove label %q on #%d: %w", name, opts.IssueNumber, err))
				continue
			}
		}
		res.Removed = append(res.Removed, name)
	}
	return res, errors.Join(errs...)
}

// HoldOptions configures /hold and /hold cancel execution on a pull request.
type HoldOptions struct {
	Owner                     string
	Repo                      string
	PRNumber                  int
	CommentAuthor             string
	CommentAuthorType         string
	CommentAuthorAssociation  string
	RequireTrustedAssociation bool
	CommentBody               string
	DefaultBranch             string
	HoldLabel                 string
	DryRun                    bool
}

// HoldResult records what /hold or /hold cancel did.
type HoldResult struct {
	Action       HoldAction
	Authorized   bool
	Changed      bool
	HeadSHA      string
	SkippedCause string
}

// RunHold parses and executes authorized /hold and /hold cancel commands on an open PR.
// Only default-branch OWNERS approvers (not reviewer-only entries) may hold or unhold.
func RunHold(ctx context.Context, client HoldClient, opts HoldOptions) (*HoldResult, error) {
	if opts.DefaultBranch == "" {
		opts.DefaultBranch = DefaultBranch
	}
	if opts.HoldLabel == "" {
		opts.HoldLabel = DefaultHoldLabel
	}
	action := ParseHoldCommand(opts.CommentBody)
	res := &HoldResult{Action: action}
	if action == HoldNone {
		res.SkippedCause = "no /hold command found"
		return res, nil
	}
	if action == HoldAmbiguous {
		res.SkippedCause = "comment contains both /hold and /hold cancel"
		return res, nil
	}
	if isBotAuthor(opts.CommentAuthor, opts.CommentAuthorType) {
		res.SkippedCause = "bot comments are ignored"
		return res, nil
	}
	if strings.TrimSpace(opts.CommentAuthor) == "" {
		res.SkippedCause = "comment author is empty"
		return res, nil
	}
	if opts.RequireTrustedAssociation && !IsTrustedAssociation(opts.CommentAuthorAssociation) {
		res.SkippedCause = fmt.Sprintf("author_association %q is not an org member or collaborator", opts.CommentAuthorAssociation)
		return res, nil
	}

	_, tree, err := owners.LoadFromBranch(ctx, client, opts.Owner, opts.Repo, opts.DefaultBranch, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to load %q OWNERS: %w", opts.DefaultBranch, err)
	}
	if !tree.IsAnyApprover(opts.CommentAuthor) {
		res.SkippedCause = fmt.Sprintf("%q is not an approver in %s OWNERS", opts.CommentAuthor, opts.DefaultBranch)
		return res, nil
	}
	res.Authorized = true

	pr, err := client.GetPullRequest(ctx, opts.Owner, opts.Repo, opts.PRNumber)
	if err != nil {
		return nil, fmt.Errorf("failed to get PR #%d: %w", opts.PRNumber, err)
	}
	if pr.State != "open" {
		res.SkippedCause = fmt.Sprintf("PR #%d is %s", pr.Number, pr.State)
		return res, nil
	}
	res.HeadSHA = pr.Head.SHA

	existingLabel := ""
	for _, l := range pr.Labels {
		if strings.EqualFold(l.Name, opts.HoldLabel) {
			existingLabel = l.Name
			break
		}
	}

	switch action {
	case HoldAdd:
		if existingLabel != "" {
			res.SkippedCause = fmt.Sprintf("PR #%d already has label %q", pr.Number, existingLabel)
			return res, nil
		}
		if !opts.DryRun {
			if err := client.AddLabels(ctx, opts.Owner, opts.Repo, pr.Number, []string{opts.HoldLabel}); err != nil {
				return nil, fmt.Errorf("failed to add hold label %q on PR #%d: %w", opts.HoldLabel, pr.Number, err)
			}
		}
		res.Changed = true
	case HoldCancel:
		if existingLabel == "" {
			res.SkippedCause = fmt.Sprintf("PR #%d does not have label %q", pr.Number, opts.HoldLabel)
			return res, nil
		}
		if !opts.DryRun {
			if err := client.RemoveLabel(ctx, opts.Owner, opts.Repo, pr.Number, existingLabel); err != nil {
				return nil, fmt.Errorf("failed to remove hold label %q on PR #%d: %w", existingLabel, pr.Number, err)
			}
		}
		res.Changed = true
	}
	return res, nil
}

func lowerSet(items []string) map[string]struct{} {
	m := make(map[string]struct{}, len(items))
	for _, s := range items {
		trimmed := strings.TrimSpace(s)
		if trimmed != "" {
			m[strings.ToLower(trimmed)] = struct{}{}
		}
	}
	return m
}
