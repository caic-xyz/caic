# Development

Dependencies to build locally from scratch including the frontend:

- Go
- make
- Node.js 26
- pnpm 12
- uv

From the repository root:

```bash
make build
```

## Verification

Run `make fix`, `make verify`, and `make test` from the repository root.
Run `make test-e2e` for browser coverage, or one spec with
`make test-e2e FILES=e2e/tests/account-menu.spec.ts`. Both run SDK generation,
then reuse the frontend bundle if its inputs and output still match the
fingerprint recorded by the last successful build.

The checkout and tool caches must be writable. On Linux, relay tests also
require child processes to write `/proc/self/oom_score_adj`.

## CPU throttling under host memory pressure

After 5 seconds with at least 80% of host RAM in use, caic halves eligible
task quotas, rounds down, and limits the result to one or two CPUs.
The same policy kicks in after 30 seconds without a valid host RAM reading,
including at startup. Tasks that become eligible while throttling is active
also have their quota reduced.
On macOS with Docker Desktop, the pressure signal comes from the Mac
running caic. Throttling requires an engine ID and a baseline above one
CPU from an existing metadata read, and issues no inspection commands.

After 15 seconds of valid host RAM readings at or below 75%, caic restores
the original quotas. Quotas survive stats stream reconnects. The down-arrow
badge follows confirmed quota changes even while container samples are
stalled. The Performance CPU chart shades confirmed throttle periods within
the retained sample window.

caic also attempts to restore quotas when a task leaves monitoring and
during graceful shutdown. caic owns a quota while the task is throttled and
restores the recorded baseline. After an abrupt exit or a failed restore, use the
original quota from the server log with `docker update --cpus` or
`podman update --cpus` on the affected container.

## View a recorded task log

The fake server shows a recorded task log as a terminal task, parsed by the
harness that wrote it. It serves the last built bundle, so build first:

```bash
make build
scripts/run-dev.py --trace ~/.cache/caic/tasks/<task>.jsonl
```

Open <http://localhost:2242> and select the task. Fake-agent tasks started in
this server do not parse.

## Frontend design

[The frontend design direction](frontend/docs/DESIGN.md) defines caic's brand,
visual style, and interaction character. Apply it to new and touched components;
it does not call for a full UX redesign. See [frontend/AGENTS.md](frontend/AGENTS.md)
for implementation and validation rules.

## End-to-end failures

`make test-e2e` prints a summary of every failed Playwright trace before the
fake server logs. Read it in order: a document request marked `no response` is
still in flight, and Playwright holds every locator query until a pending
navigation commits, so such a request explains an assertion that stalls.
Summarize a downloaded artifact with the same tool, and keep each `trace.zip`
beside its `requests.json`, which holds the requests:

```bash
uv run --locked python scripts/summarize_playwright_trace.py test-results
uv run --locked python scripts/summarize_playwright_trace.py trace.zip --logs 0
```

Repeat one spec when the failure looks timing-dependent. Every round starts its
own fake backend, so in-memory fake state such as device-code limits and
fixtures resets; `--repeat-each` keeps one server and trips those limits instead
of reproducing the failure:

```bash
make test-e2e FILES=e2e/tests/device-login.spec.ts ROUNDS=5
```

Traces omit DOM snapshots, which slow every test. To step through the page in
Trace Viewer, record them for one spec:

```bash
make test-e2e FILES="e2e/tests/device-login.spec.ts --trace retain-on-failure"
```

## Profiling

Enable profiling with the `[debug]` settings documented in
[contrib/config.toml](contrib/config.toml).

Analyze the output:

```
go tool pprof -http=:7010 ~/.cache/caic/cpu.prof
go tool trace -http=:7010 ~/.cache/caic/trace.out
```

The execution trace captures named tasks and regions for each server startup
phase: repo discovery, log loading, container listing, runner initialization,
and per-container adoption (with sub-regions for relay status checks, relay
output reads, and message loading). Start the server, let it initialize, stop
it with Ctrl-C, then open the trace viewer to see where time is spent.

## Relay Failure and Recovery

The [relay](backend/internal/agent/relay/relay_v2.py) is a persistent Python daemon
(`relay.py`) running inside each container. It keeps the coding agent process
alive across SSH disconnections and backend restarts, logging all I/O to
`/tmp/caic-relay/output.jsonl`.

On server startup, caic automatically recovers retained containers whose relay
or runtime died, including OOM failures, when validated task history contains
accepted input and a saved conversation for Claude, Codex, OpenCode, or Pi. It
preserves archived task history and resumes the exact session idle, without
replaying the initial prompt. Pi uses `--session <id>` for this.

Stop and purge intent is persisted before shutdown, so deliberate stops remain
stopped even if the server restarts midway through the operation. Revival clears
that intent before restarting the runtime. Incomplete startup failures and
unresumable harnesses require manual recovery; automatic recovery runs once per
startup and leaves failures retryable.

### Diagnostics

The relay writes diagnostics to `/tmp/caic-relay/relay.log` inside the
container. SSH in to inspect:

```bash
ssh <container-name>
cat /tmp/caic-relay/relay.log
```

The backend also tests relay health via socket + PID liveness. When a relay is
dead during server startup, the full `relay.log` tail is logged at the `WARN`
level. Check the server logs for lines containing `"msg":"log from dead relay"`.

### Manual Restart (Development Only)

If the relay dies during development, you can restart it inside the container
without going through the full revive cycle:

```bash
ssh <container-name>

# Inspect what went wrong.
cat /tmp/caic-relay/relay.log

# Kill any stale agent process that may still be running.
pkill -f "<agent>" || true

# Clean stale socket so serve-attach can start.
rm -f /tmp/caic-relay/relay.sock

# Start a new relay with --resume to continue the session.
python3 /tmp/caic-relay/relay.py serve-attach \
  --dir /home/user/src/<repo> \
  -- <agent> --resume <session-id>
```

The agent restores context from its own saved session. The relay replays
`output.jsonl` to the backend when it attaches. Restart the server to let
container import reconnect to the live relay.

### Common Failure Modes

| Symptom                      | Likely Cause                                 | Recovery                                                                      |
| ---------------------------- | -------------------------------------------- | ----------------------------------------------------------------------------- |
| Socket exists but PID stale  | Agent subprocess crashed, daemon still alive | Kill stale pid, `rm -f /tmp/caic-relay/relay.sock`, restart relay             |
| No socket, container running | Relay daemon died (OOM, crash)               | Check `relay.log`; restart caic for automatic recovery, or revive manually    |
| Relay alive but attach fails | Race between check and attach                | Retry attachment; if the relay died, stop and revive the task                 |
| Graceful stop times out      | Agent subprocess ignores SIGINT/SIGTERM      | Relay escalates to SIGKILL; check `relay.log` for the shutdown watchdog trace |
