# Container runtime abstraction and its md implementation

Generated from first-line comments by `scripts/update_agents_file_index.py`. Do not edit below the heading.

- `git_tags.go`: Converts tag selection globs to the regular expression used by md.
- `git_tags_test.go`: Tests translating whole-name Git tag globs for md.
- `mdruntime/backend.go`: Backend adapts md containers to runtime.System for launching and managing runtime instances.
- `mdruntime/backend_test.go`: Tests and benchmarks Backend runtime operations, file transfers, and disk-usage parsing through fake md seams.
- `mdruntime/container.go`: md runtime adapter: md client, container instances, slog line writer
- `mdruntime/container_test.go`: Tests for md runtime adapter configuration initialization and defaults.
- `mdruntime/cpu_quota.go`: Keeps temporary CPU quota changes tied to immutable container identities.
- `mdruntime/cpu_quota_test.go`: Tests quota ownership across engine updates and metadata refreshes.
- `mdruntime/git_status.go`: Git probes compare worktrees against upstream merge bases or parent Gitlinks and measure fetched turns.
- `mdruntime/git_status_test.go`: Tests and benchmarks for parsing machine-readable git branch, commit, and working-tree status output.
- `mdruntime/processes.go`: Process inspection combines ps output with Linux procfs descriptor counts into runtime process snapshots.
- `mdruntime/processes_linux_test.go`: Regression test for process start times under md's clobbered UTC zoneinfo.
- `mdruntime/processes_test.go`: Tests and benchmarks for parsing process snapshots from md containers.
- `router.go`: Runtime router multiplexes task runtime operations across backend instances.
- `router_external_test.go`: Tests for runtime router backend selection and namespacing.
- `runtimetest/cpu_throttle.go`: In-memory quota control for tests of runtime CPU throttling.
- `runtimetest/fake.go`: test doubles: FakeBackend instance lifecycle, signal delivery, RepositorySpy
- `runtimetest/info.go`: In-memory runtime.Monitor, Inventory, and PrivilegeInfo test double.
- `runtimetest/system.go`: Runtime system test double.
- `ssh_control.go`: Shared SSH ControlMaster and connection timeout policy for runtime and agent commands.
- `ssh_control_test.go`: Tests for runtime SSH ControlMaster lifecycle and shared SSH command policies.
- `ssh_control_unix.go`: Instance-scoped SSH ControlMaster socket directories, 0700 per-user setup, and stale directory cleanup on Unix.
- `ssh_control_unix_test.go`: Tests Unix-specific 0700 per-user SSH control directory enforcement and stale instance directory sweeping.
- `ssh_control_windows.go`: Disables SSH ControlMaster socket paths and cleanup on Windows, where OpenSSH does not support them.
- `types.go`: runtime interfaces: System, Lifecycle, Repository, Files, Monitor, instance metadata, qualified IDs, events
- `types_test.go`: Tests instance ordering helpers.
