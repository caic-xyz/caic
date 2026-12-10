# Pending caic release notes

## Features

- `task_get_detail` returns `containerLogPath`, the task log path inside the calling task's container, when one of that task's custom mounts exposes the caic task-log directory.
- New task checkouts include host Git tags by default, so pre-push checks can find previous releases. Each user can turn off **Mirror Git tags** under **Settings → General → Container** or filter tags with `gitTagGlobs` in their preferences file.
- Monitoring System refreshes automatically as new host measurements arrive.
- Host resource measurements refresh every five seconds while a task is working and every thirty seconds when all tasks are idle. Active containers continue streaming resource measurements. Idle containers refresh every thirty seconds, and tasks with background work retain the active cadence while waiting or asking for input.
- When you ask to see your tasks on connected glasses, supported yes and no gestures move between pages of tasks. Image cards also support paging by swipe. On text cards, swipes scroll within the page. Paging requires a Go Mode client with glasses input support.
- Task cards show how many submodules changed. The changes view compares a detached submodule with the commit pinned by its parent, clearing already-pushed changes when the parent advances.
- Under sustained host memory pressure or after 30 seconds without a valid host memory reading, caic caps eligible tasks at two CPUs. It restores the original quotas after 15 seconds of healthy readings. Task badges and the performance history show when throttling took effect.
- Purging a task cleans up its host branch when the observed tip is clean, merged, unchanged, and unused by host worktrees.
- Monitoring System and task Performance charts now share consistent card styling, left-anchored byte Y axes for Memory and Disk, and left-aligned Network TX/s. Both views drop the bottom resource sample table (and System drops the per-CPU meter grid), Usage daily charts no longer repeat Y-axis tick labels at small values, and header/task-card resource tooltips use the same format.
- A task whose harness refused its turn for quota is in the new **out of quota** state until the quota resets, then returns to **waiting**. caic sends the change on the task-list stream and to MCP clients, and Go Mode alerts when a task runs out of quota and again when its quota is available. The quota refusal is not reported as a turn error, before or after the reset. The task card shows only the time until the reset and shows **Continue in new agent** as an icon beside the reset time. A message queued for an out-of-quota task is delivered when its quota resets. The quota warning stays until the reset and can no longer be dismissed. While a task is out of quota, `task_get_detail` returns the blocking quota in `rateLimit` and its reset time in the summary. The quota alerts in Go Mode, the task `rateLimit.blocked` field, the card countdown, and the quota warning in task detail follow the task state only: a running task is never reported as blocked, since some providers let a turn continue past a full quota.
- Task cards and task detail list Git repositories that an agent cloned directly in `~/src` outside the task's repositories. caic does not synchronize these clones to the host. A row with changed or untracked files, unpushed commits, stashes, or an unreadable state marks work at risk. Purge asks for confirmation and names these repositories, even when the purge recovery delay is enabled.
- Stopping a task's container returns immediately instead of waiting 10 seconds for the runtime to kill it. Containers started by an earlier caic keep waiting until they are recreated.
- On Linux hosts whose user ID or group ID is not 1000, new task containers no longer copy the image's home directory at start, so they start faster and forking or removing them no longer copies or deletes gigabytes. The first image build after upgrading takes longer. Changing caches, SSH keys or mounts no longer reinstalls coding agents in the image.
- The embedded voice gateway's **Gemini Live** choices use `gemini-4-live`, and it adds the **Cohere Transcribe 2** recognizers: hosted through `COHERE_API_KEY`, or local on a CPU. A customized `voice-choices.toml` keeps its own choices.

## Upgrading

- The API, SSE, and MCP task `state` can be `out_of_quota`, which replaces `waiting` while a quota blocks the task. Update clients that wait for `waiting` to also accept `out_of_quota`, and upgrade Go Mode and SDK clients together with caic.
- Caic discovers runtimes through md. Docker requires Buildx and enabled BuildKit. Install the Docker Buildx plugin and unset `DOCKER_BUILDKIT` or set it to `1` before restarting caic. If Docker fails discovery, caic can use Podman when it is available.
- On Linux amd64, caic v0.5.6 through v0.8.1 look for the retired `linux_x86_64` archive when updating. Rerun the [current installer](https://caic.xyz/install.sh) to upgrade directly, or manually install [v0.16.0](https://github.com/caic-xyz/caic/releases/tag/v0.16.0) before resuming automatic updates.
- Update clients that still use `/api/voicegateway/v1` to voice gateway v2 before upgrading caic. The embedded gateway now serves v2 only.
- The embedded voice gateway reads `voice-choices.toml` from Go Mode v0.7.1, which states where each stage runs in one `server` key. A customized file that still uses `remote` or `llamacppsrv`, or an `engine = "whistle"` recognizer, fails to load. Rename `remote` to `server`, replace `llamacppsrv = true` with `server = "managed"`, add `server = "managed"` to each `provider = "llamacpp"` `[[asr]]` and `[[tts]]` entry and each `nemospeech`, `vosk` and `kittentts` entry, and remove the Whistle recognizer. [Go Mode's v0.7.1 release notes](https://github.com/gomodedev/gomode/releases/tag/v0.7.1) list every step.
- The embedded voice gateway requires I-JSON. Send voice messages in valid UTF-8 with unique object keys. The gateway sends empty tool-call arguments as `{}`.
- Send OAuth parameters in valid UTF-8. caic's OAuth endpoints return `invalid_request` for invalid UTF-8.
- If you use browser voice with `mode = "external"` and the gateway is on a different origin from caic, upgrade the standalone Go Mode gateway before upgrading caic. Use a gateway release that allows `X-Request-ID` and `Idempotency-Key` in CORS preflights. With gateway v0.6.0, the browser blocks voice requests.
- caic reads `preferences.json`, `settings.json`, `users.json`, and its other JSON files more strictly. A member name must match the case caic writes and appear once per object; caic used to accept another case and keep the last duplicate. Before upgrading, check the files you edit by hand.
- The API and SSE streams send times and durations as Unix seconds with millisecond precision, for example `1767225600.123`, instead of RFC 3339 strings and nanosecond integers. MCP tool results and resources keep RFC 3339 times. `purgeDelay` and `cpuTime` are in seconds. Lists that used to be `null` are `[]`. Upgrade the web UI, Go Mode, and SDK clients together with caic.
- Every API SSE stream (the task list, usage, and task history) sends a heartbeat as its first frame. The heartbeat's `period` field gives the interval in seconds until the next heartbeat. Task-list heartbeats carry the payload in `heartbeat`, and task history sends `heartbeat` events instead of repeating its last checkpoint. To detect a stalled connection, an SDK client times silence from the announced period instead of a fixed interval. The web UI reconnects after three silent periods. Upgrade the web UI, Go Mode, and SDK clients together with caic.
- caic's request bodies, harness output, and forge responses are matched case-sensitively and reject duplicate member names and invalid UTF-8.
- On first start, caic migrates `users.json`, the sessions file, and `preferences.json` to their next version, and task logs and the metrics log write times as Unix seconds. Older caic releases cannot read the migrated files; keep a backup to roll back. Existing task logs stay readable.
- In the TypeScript SDK, `EventToolUse.input`, `TaskToolInputResp.input`, and the values of `TaskListEvent.patch` and `ErrorResponse.details` are `unknown` instead of `any`; narrow them before use. In the Swift SDK, the `index` of `HistoryEvent`, `HistoryPosition`, `HistoryTurn`, and `HistoryTurnEstimate` is `Int` instead of `UInt32`. The wire format is unchanged.
- An API error response no longer includes the underlying cause in `error.message`; it holds only the client-facing message, and an unexpected failure reads `internal server error`. Each response carries the `X-Request-ID` header, and each JSON API error response holds the same ID in `error.request_id`; plain-text errors, such as an unknown route, carry only the header. caic keeps a valid `X-Request-ID` that the client sends and generates one otherwise. The server log records the full error with that ID as `rid`. To report a failure, quote the request ID. The TypeScript, Kotlin, and Swift SDK error types expose it. Scripts that match the text of a cause in `error.message` must use `error.code` instead.
- On first start, caic discards and rebuilds the harness model, forge, and task header caches. A restored task with a pull request can then receive its CI result once more, and caic can retry its automatic merge or repair.

## Fixes

- Codex quota notifications that omit usage no longer replace the previous
  reading with zero. A reported zero still updates quota normally.
- Usage shows the latest reading for each provider quota window after a
  server restart. Replayed task logs retain their original observation times.
- A task's duration counts the wall time while its agent or a background
  subagent works. The task card no longer counts up while only a background
  command runs and no longer drops back when a background subagent ends. The
  API `turnStartedAt` is absent while a task runs only background commands.
  Finished tasks keep their recorded duration.
- When a fresh account reading confirms an early reset for a Codex or shared
  Claude Code subscription window, caic clears that block and delivers queued
  prompts once all blocking windows are available. Checks continue with Usage
  closed. Separately configured and restored Codex tasks can recover when
  their runtime confirms availability for the blocked window. Claude Code
  tasks restored after a caic restart keep their scheduled reset. Usage still
  includes shared-window observations from restored tasks configured for the
  host account. Model-specific quota stays on the task and keeps its own reset.
- Commands that finish after Codex hits its usage limit show their output and completion on the original tool calls.
- After caic restarts, a task whose agent kept running reconnects at once instead of after 10 seconds, and **Stop**, **Restart**, and **Clear context** work during that time instead of failing with "task lifecycle operation is in progress". Containers started by an earlier caic keep the 10-second reconnect until they are recreated.
- After caic restarts a Pi agent during a run, a prompt that the new process rejects ends the turn instead of leaving the task running.
- After caic restarts a Codex agent during a turn, the next turn's usage no longer includes the interrupted turn's tokens, which were estimated a second time.
- A task no longer shows a background command or subagent as running after caic restarts its ACP agent (Antigravity, DeepSeek Harness, OpenCode). The restarted agent never reports work that the previous agent process started.
- The daily image prune removes untagged md images on Docker 29 again. Docker 29 stopped listing untagged images by default, so earlier specialized builds and fork snapshots piled up and could fill the disk. The prune now also removes earlier copies of the md base image that a newer pull left untagged. Run `md prune` once after upgrading to reclaim them.
- caic no longer drops Docker and falls back to Podman when `docker buildx version` takes more than 5 seconds on a loaded host.
- Long paths in the file viewer shorten from the left, keeping the filename visible when space is limited.
- CI reads all GitHub check pages before deciding whether a commit passed and refreshes older cache entries that may be partial. A temporary error fetching a cancelled job’s annotations defers the CI decision while caic retries.
- Task CI badges refresh after an incomplete run is rerun on the same commit, including when caic polls GitHub without an App.
- CI shows gray when GitHub Actions reports that a job could not acquire a runner and the other checks pass. Fix CI and automatic repair remain available for actual failures.
- The web UI bootstrap data escapes `<`, `>`, and `&`, so a task title cannot close the inline script.
- Forked tasks show their own Tailscale link as soon as their container is ready and has a MagicDNS address.
- Revived tasks keep their last disk reading until a new run supplies a fresh measurement. In a multi-runtime setup, disk readings appear as each runtime finishes measuring.
- Active tasks keep their resource history coming in when other tasks start, stop, or go idle.
- Stopping a task reuses its final writable-layer reading and avoids an extra runtime disk scan.
- Voice task selection moves only the tab for that voice conversation, so another tab on the same account stays on its current task.
- Purging a task as soon as its session is ready after revival or server restart now completes reliably.
- If a runtime stop fails, use Purge on the stopping task to retry. The action is available in the task list and the task detail header.
- In a browser that allows caic notifications, "is ready" and "quota is available" notifications now appear while the caic tab is hidden, including for a task that became ready while the connection was down. The web UI keeps its task list connected while hidden only in that case.
- Revived sessions that confirm startup skip the fixed ten-second verification wait, so Stop and Purge can proceed sooner.
- Stopped tasks retain their last measured writable-layer disk usage after a server restart. The final measurement has a 10-second limit, and caic keeps any size returned with a runtime warning.
- The Disk panel in Task Performance shows when the first measurement is pending and when disk usage is unavailable.
- Live task disk usage refreshes every five minutes while the task is active and every fifteen minutes while it is idle. When a task starts or stops, caic measures the affected container immediately.
- Task disk usage uses Docker's or Podman's reported writable-layer size when caic cannot measure the layer directly on the host.
- A `preferences.json` user entry without `settings` now loads with the default settings instead of failing validation.
- In the Swift SDK, `ApiError.details` holds the `details` of an error response instead of `nil`.
- Running Antigravity (`agy`) subagents now appear on the task summary card and in the task detail background strip.
- When Antigravity (`agy`) reports that its subscription quota is reached, the turn ends as failed and the task shows the quota limit until the reported reset time, instead of showing the notice as a successful reply.
- When Codex refuses a turn because the account's usage limit is reached, the task shows the quota limit until the time Codex gives to try again, instead of only a failed turn.
- When a Codex command outlives its turn, its output and result appear under the original tool call. The turn's answer and completion status remain visible while the command runs.
- Transcript result events can include `finalWithPendingTools` when the reply is complete and the calls listed in `pendingToolUseIDs` continue independently.
- Restarting the caic server no longer disconnects unrelated SSH sessions to md containers. caic and md now share instance-scoped SSH `ControlMaster` sockets in a `0700` per-user directory instead of enabling shared multiplexing in `~/.ssh/config.d/`, caic removes its own socket directory on shutdown, and it sweeps orphaned directories from dead processes on startup.
- Container Git probes, file reads, process inspection, pre-push hooks, and relay sessions now share caic's unified SSH policy with a 10-second connect timeout and `ServerAliveInterval=0`, avoiding spurious ControlMaster teardowns during host swap stalls even when `~/.ssh/config` enables keepalives globally.

## Documentation updates

- In `docs.caic.xyz/caic/configuration.md`, document **Mirror Git tags** and the optional `settings.gitTagGlobs` list in each user's `preferences.json` entry. An omitted list selects all tags, `[]` disables mirroring, and patterns such as `["v*", "release/*"]` select matching whole tag names. The checkbox preserves an enabled list when saving other settings. Turning it off clears the list, and turning it back on selects all tags. Forks inherit the source checkout’s tags for existing mappings.
- In `docs.caic.xyz/caic/installation.md`, document Buildx and enabled BuildKit as Docker requirements.
- In `docs.caic.xyz/caic/installation.md`, add the one-time upgrade instructions for Linux amd64 installations running v0.5.6 through v0.8.1.
- In `docs.caic.xyz/caic/voice.md`, explain that task navigation follows the browser tab or hosted Go Mode page for the active voice conversation.
- In `docs.caic.xyz/caic/voice.md`, document task card paging. Explain yes/no for the next/previous page, swipes for paging on image cards and line scrolling on text cards, and that available gestures depend on the glasses and firmware. If the task list changes during paging, ask to see the tasks again.
- In `docs.caic.xyz/caic/tasks.md`, explain the submodule count and the parent commit used for the diff. In the performance section, explain that sustained host memory pressure or 30 seconds without a valid host memory reading temporarily caps eligible tasks at two CPUs. Describe how the normal quota affects the reduced quota, the recovery window, and where to see the reduction.
- In the “Stop or purge” section of `docs.caic.xyz/caic/recovery.md`, explain the host branch cleanup conditions and why a branch with a changed tip or an active worktree is retained. Clarify that revival cancels the previous scheduled purge, that a new purge can be requested once the session is ready, and where to retry Purge while the task is stopping.
- In the performance and monitoring sections of `docs.caic.xyz/caic/tasks.md`, explain the active and idle resource measurement cadences for tasks and the host, including how background work keeps a task active. Describe how System refreshes automatically as host measurements arrive. Explain the Disk chart's waiting and unavailable states, its five-minute active and fifteen-minute idle refresh intervals, and that a stopped task's last measured writable-layer disk usage persists across server restarts and remains visible until a fresh reading arrives after revival. Explain that disk readings can arrive at different times across runtimes. Explain that caic can use Docker's or Podman's reported writable-layer size when the layer cannot be measured directly on the host.
- In `docs.caic.xyz/caic/voice.md`, document the gateway-first upgrade for cross-origin browser voice. At release time, name the first published Go Mode gateway tag containing `8344f4c` in the guide and release body.
- In `docs.caic.xyz/caic/voice.md`, document the v2 upgrade, the I-JSON requirement for voice messages, and the UTF-8 requirement for OAuth parameters.
- In `docs.caic.xyz/caic/api.md` and `docs.caic.xyz/caic/mcp.md`, document that API and SSE times are Unix seconds with millisecond precision, durations are seconds, and MCP tool results and resources use RFC 3339 times.
- In `docs.caic.xyz/caic/api.md`, document `error.request_id`, the `X-Request-ID` request and response header, and that the server log records the cause of an error under that ID.
- In `docs.caic.xyz/caic/api.md`, explain that every SSE stream sends a heartbeat with its liveness `period` first on each connection and once per period after that. Tell clients to time silence from that period.
- In `docs.caic.xyz/caic/configuration.md`, state that `purgeDelay` in `preferences.json` is in seconds.
- In the “Preferences” section of `docs.caic.xyz/caic/configuration.md`, state that member names in a hand-edited `preferences.json` must match case and appear once, and that a user entry without `settings` uses the default settings.
- In `docs.caic.xyz/caic/tasks.md`, describe unmapped repositories: caic scans the top level of `~/src` in the container at each turn end, after revival, and before stopping; the task card shows each clone with a link-off badge, and Purge names clones with work at risk. Explain that caic does not synchronize them to the host.
- Quota warnings in task detail name the same window as the quota badge. A
  Codex warning reads "84% of 5h quota used" instead of "84% of primary quota
  used", and Claude Code warnings read "5h" and "7d" instead of "5-hour" and
  "7-day". The rate-limit SSE event carries the window in `quotaWindow`.
