# Pending caic release notes

## Features

- Task cards show how many submodules changed. The changes view compares a detached submodule with the commit pinned by its parent, clearing already-pushed changes when the parent advances.
- Under sustained host memory pressure, caic reduces eligible tasks' CPU quotas. Task badges and the performance history show when throttling took effect.
- Purging a task cleans up its host branch when the observed tip is clean, merged, unchanged, and unused by host worktrees.
- Monitoring System and task Performance charts now share consistent card styling, left-anchored byte Y axes for Memory and Disk, and left-aligned Network TX/s. Both views drop the bottom resource sample table (and System drops the per-CPU meter grid), Usage daily charts no longer repeat Y-axis tick labels at small values, and header/task-card resource tooltips use the same format.

## Upgrading

- If you use browser voice with `mode = "external"` and the gateway is on a different origin from caic, upgrade the standalone Go Mode gateway before upgrading caic. Use a gateway release that allows `X-Request-ID` and `Idempotency-Key` in CORS preflights. With gateway v0.6.0, the browser blocks voice requests.

## Fixes

- Purging a task as soon as its session is ready after revival or server restart now completes reliably.

## Documentation updates

- In `docs.caic.xyz/caic/tasks.md`, explain the submodule count and the parent commit used for the diff. In the performance section, explain that memory pressure on the host can temporarily lower a task's CPU quota and where to see it.
- In the “Stop or purge” section of `docs.caic.xyz/caic/recovery.md`, explain the host branch cleanup conditions and why a branch with a changed tip or an active worktree is retained. Clarify that revival cancels the previous scheduled purge and a new purge can be requested once the session is ready.
- In `docs.caic.xyz/caic/voice.md`, document the gateway-first upgrade for cross-origin browser voice. At release time, name the first published Go Mode gateway tag containing `8344f4c` in the guide and release body.
