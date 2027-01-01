# Forge abstraction, GitHub and GitLab clients, and the CI result cache

Generated from first-line comments by `scripts/update_agents_file_index.py`. Do not edit below the heading.

- `forge.go`: forge interface: Forge, Commenter, PR, check runs, CI status, remote URL parsing
- `forge_test.go`: Tests for forge package utilities.
- `forgecache/data/v2/data.go`: forge cache schema v2: per-commit CI check results, notification dedup timestamps
- `forgecache/data/v2/schema.go`: Storage schema specification for the CI results and notification cache file.
- `forgecache/forgecache.go`: CI results cache: terminal check-run results, JSON file persistence, commit keys
- `forgecache/forgecache_test.go`: Tests CI cache versioning, recovery, pruning, and notification deduplication.
- `forgemgr/forgemgr.go`: forge client resolution: PATs, GitHub App installations, user OAuth tokens, rate-limit throttles
- `forgemgr/forgemgr_test.go`: Tests for forge Manager.
- `github/app.go`: GitHub App authentication via RS256 JWT and installation access tokens.
- `github/app_test.go`: Tests that GitHub App credentials stay with the GitHub API across redirects.
- `github/conditional.go`: Conditional GitHub requests: replays an unchanged response on 304, which does not count against the rate limit.
- `github/conditional_test.go`: Tests that unchanged polled responses are replayed, per credential and with their pagination.
- `github/github.go`: GitHub REST client: repository creation, PR create, find and merge, check runs, Actions job logs, HTML error trimming
- `github/github_test.go`: Tests GitHub check pagination, annotation retries, API errors, and job log extraction.
- `github/webhook.go`: Signature verification and payload types for GitHub webhook events.
- `github/webhook_test.go`: Tests for GitHub webhook signature verification.
- `gitlab/gitlab.go`: GitLab REST client: merge requests, pipeline job statuses, MR, job and compare URLs
- `gitlab/gitlab_test.go`: Tests streamed GitLab job excerpts and download read/close failures.
- `gitlab/webhook.go`: Payload types for GitLab webhook events.
- `log_excerpt.go`: Bounded CI log excerpts retain failing-step diagnostics and head/tail context while streaming downloads.
- `log_excerpt_test.go`: Tests bounded streamed CI excerpts, diagnostic selection, UTF-8 and source failures.
- `ratelimit.go`: Rate limits of a forge: holds back requests until the reset time and reports it to callers.
- `ratelimit_test.go`: Tests that a rate-limited credential sends no request until its reset time.
