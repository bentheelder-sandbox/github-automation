# Slash Commands

Comment handlers read the webhook JSON payload directly from `GITHUB_EVENT_PATH` inside the Go CLI rather than interpolating comment text into shell scripts.

## Parsing And Authorization

- Commands are parsed line by line (case-insensitive, leading and trailing whitespace trimmed).
- Fenced code blocks, HTML comments, and markdown blockquotes (`>`) are ignored.
- Standalone commands (`/retest`, `/ok-to-test`, `/enqueue`, `/hold`, `/hold cancel`) must appear alone on their own line; lines with trailing arguments are ignored. Label commands (`/label <name>`, `/remove-label <name>`) take one label per line as the trimmed remainder after the command prefix so labels with spaces work without quoting.
- Comments from bots (`user.type == "Bot"` or login ending in `[bot]`) are ignored.
- `/retest`, `/ok-to-test`, `/enqueue`, and `/hold` apply only to pull requests; `/label` and `/remove-label` work on both issues and pull requests.
- Callers are authorized against live `OWNERS` on `default_branch` (`main` by default). Any `approver` or `reviewer` listed in any `OWNERS` file qualifies for `/retest`, `/ok-to-test`, `/enqueue`, and normal `/label` / `/remove-label` commands; `/hold` and approver-tier labels (`ready-for-pr` by default) require an `OWNERS` `approver`. The example caller workflows filter `issue_comment` events to `OWNER`, `MEMBER`, and `COLLABORATOR` associations before allocating a runner; the Go handlers authorize on non-bot `OWNERS` membership alone (matching `owners-check`, `retest`, and `merge-queue`, since `merge-bot` lacks org `members: read` and GitHub returns `CONTRIBUTOR`/`NONE` on REST API fetches for private org members).

## `/retest`

Handled by `retest` using `GITHUB_TOKEN` (no extra secrets) on open pull requests.

- Selects the latest `pull_request` workflow run per workflow path (falling back to workflow name) matching the pull request's head SHA, head branch, head repository, and PR number (when populated on the run payload).
- Skips the current workflow run and excluded workflows. Defaults are `automation-nudge.yaml`, `owners-review-trigger.yaml`, `pr-gate.yaml`, `retest.yaml`, and `label.yaml` (matched by filename, filename without `.yaml`/`.yml`, or workflow name), configurable via `exclude_workflows` or `--exclude-workflows`.
- For completed latest runs, requests `rerun-failed-jobs` on `failure` and `timed_out`, and requests a full workflow `rerun` on `cancelled`.

## `/ok-to-test`

Handled by `retest` using `GITHUB_TOKEN` (no extra secrets) on open pull requests to unblock first-time fork runs awaiting approval (`action_required`).

- Uses the same `default_branch` `OWNERS` check as `/retest`, except the pull request author cannot approve runs on their own pull request (`comment.user.id == pr.user.id`). Positive numeric IDs for both users, a non-empty `pr.created_at`, and a non-empty `comment.created_at` timestamp are required.
- Checks the pull request's GraphQL `HEAD_REF_FORCE_PUSHED_EVENT` timeline and skips `/ok-to-test` if the head was force-pushed at or after `comment.created_at` or if `pr.head.sha` matches any prior force-push `beforeCommit` OID. Scans matching `pull_request` and `pull_request_review` runs on `pr.head.sha` (requiring matching `head_branch` and `head_repository` on both event types, excluding the current run), aborts if any matching `pull_request` run was created after `comment.created_at`, and approves only the latest awaiting run per event and workflow whose `created_at` is at or after `pr.created_at`, strictly after the latest force-push (if any), and at or before `comment.created_at`. If a run is created in the same second as a force-push, approve it in the GitHub UI or push a new commit. Pull request state, head SHA, and force-push history are re-verified immediately before calling approve.

## `/enqueue`

Handled by `merge-queue` using `substrate-merge-bot` to re-enqueue an approved pull request evicted from the merge queue (for example after a CI timeout or flake) when branch checks are already green.

- In `automation-runner`, `merge-queue` is called with `--pr` and `--comment-id` instead of an event payload. It fetches the comment live, verifies `issue_url` is an HTTPS URL matching `/repos/<owner>/<repo>/issues/<pr>` with no query or fragment, and checks author type, body, and live default-branch `OWNERS` membership. When invoked directly with an `issue_comment` event payload, only `action == "created"` is accepted. Neither mode may be combined with `--dequeue`.
- Runs the same [merge-queue](merge-queue.md) checks as automatic triggers, so it cannot bypass `owners`, live `OWNERS` approval, `DO NOT MERGE`, or draft checks.
- Reconciles only the commented pull request while still checking open sibling pull requests sharing its head SHA and base branch for `DO NOT MERGE` or fetch failures.

## `/label` And `/remove-label`

Handled by `label` using `GITHUB_TOKEN` (`contents: read`, `issues: write`, `pull-requests: write`; no extra secrets) on both issues and pull requests.

- Parses up to 20 `/label <name>` and `/remove-label <name>` lines per comment (last directive wins per case-insensitive label name).
- Only existing repository labels may be applied or removed; `/label` never creates new labels. Names match existing repository labels case-insensitively and apply the repository's canonical casing.
- Requires a non-bot caller listed in any `OWNERS` file on `default_branch` (the example caller workflow also filters `issue_comment` events to `OWNER`, `MEMBER`, and `COLLABORATOR` before allocating a runner).
- Label tiers are configurable via `denied_labels`, `approver_labels`, and `root_owner_labels` workflow inputs (or `--denied-labels`, `--approver-labels`, and `--root-owner-labels` flags):
  - **Denied (never allowed via `/label`):** `DO NOT MERGE`, `needs-dco`, `milestone-ack`, `skip-issue-check` by default.
  - **Approvers only (any `OWNERS` `approver`):** `ready-for-pr` by default.
  - **Root owners only (root `OWNERS` `approver`):** empty by default.
  - **All other existing labels:** any `OWNERS` `reviewer` or `approver`.

## `/hold` And `/hold cancel`

Handled by `hold` (`pr-hold` job in `automation-runner`) using `substrate-merge-bot` (`contents: read`, `issues: write`, `pull-requests: write`) on open pull requests.

- Fetches the comment live by `--comment-id`, verifies `issue_url` matches `/repos/<owner>/<repo>/issues/<pr>`, rejects bots, and requires the caller to be listed in `approvers` in at least one `OWNERS` file on `default_branch` (`reviewers`-only entries cannot hold or unhold).
- Adds (`DO NOT MERGE`) on `/hold` and removes it on `/hold cancel`. Comments containing both `/hold` and `/hold cancel` are treated as ambiguous and ignored.
- Runs before `owners-check` and `merge-queue` in `runner-reconcile.yaml` (even when `enqueue: false` soak mode is active). When the hold label changes, `owners-check` immediately reconciles the pull request's head SHA and `merge-queue` immediately dequeues (on `/hold`) or enqueues if eligible (on `/hold cancel`). Running inside `automation-runner` avoids `GITHUB_TOKEN` event suppression on label writes.
