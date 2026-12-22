# DeepSeek Harness ACP Backend

Evidence from another harness must never establish DeepSeek delegation.

Read [EVIDENCE.md](EVIDENCE.md) before changing a parser or a DTO mapping, or
to check a wire claim.

## Recordings

`record-trace` owns regeneration of `testdata/` and the corresponding exported
discussion goldens. Keep the `native-permission` recording even though
`danger-full-access` no longer produces a permission exchange: it still covers
`PermissionApprover` should a dsh release stop honoring the mode.

Preserve the actual model route IDs that the catalog reports, such as
`deepseek-flash` and `deepseek-v4-pro`.

## Live and smoke tests

`live_test.go` provides opt-in paid checks against a disposable md SSH
target: native remote discovery and cache refresh, tools and permissions,
task-scoped MCP, an SSH disconnect during a running command, persisted
conversation resume, live/restored event uniqueness, and failed-startup cleanup.
A failed handshake must explicitly stop its relay daemon; killing the SSH
attachment alone deliberately leaves the daemon alive.

[`harness_smoke_test.go`](../../smoketest/harness_smoke_test.go) runs dsh
through the server with `CAIC_SMOKE_HARNESS=dsh` and
`CAIC_SMOKE_HARNESS_ENV=DEEPSEEK_API_KEY`.

## Ground every native DTO in dsh source

Each dsh record shape, field, tool name, output string, and lifecycle rule
that this package reads must cite the dsh source of the recorded version.
Recordings show one run; the source states the contract, such as which
values a field can take and when an update is sent. Clone the source and
check out the tag of the version under test, outside this repository:

```bash
git clone https://github.com/deepseek-ai/deepseek-harness
git -C deepseek-harness checkout dsh-v0.2.2-rc.5
```

Cite the file path, relative to the deepseek-harness root, in the code comment
or in [EVIDENCE.md](EVIDENCE.md#source-facts). Do not infer a field's meaning
from recordings, documentation summaries, or another harness.

The genai DTOs in https://github.com/maruel/genai/tree/main/providers/dsh
must agree with that source.
