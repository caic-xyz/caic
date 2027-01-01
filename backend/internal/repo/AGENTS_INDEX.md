# Git checkouts, submodules, and repository safety

Generated from first-line comments by `scripts/update_agents_file_index.py`. Do not edit below the heading.

- `checkout.go`: Checkout discovers and clones local repositories and owns prepared task branches, pushes, upstream ref refreshes, and Git snapshots.
- `checkout_registry.go`: Registry owns known repositories and their current local checkouts.
- `checkout_test.go`: Tests Checkout branch preparation and rollback, pushes, diffs, and summaries.
- `mount.go`: Repository mounts connect task branches to host checkouts and runtime paths.
- `registry.go`: Repository identity values managed by the checkout registry.
- `registry_test.go`: Tests repository identity and checkout registration.
- `remote.go`: Git commands that reach a remote: credentials of the server first, then those of the acting user.
- `remote_test.go`: Tests git remote failures and the retry with a user's credential.
- `safety.go`: Validates task preconditions and incrementally scans Git diffs for unsafe content.
- `safety_test.go`: Tests and benchmarks for task safety validation checks.
- `snapshot.go`: Git targets and ordered snapshots preserve repository summaries and identify clean task branches.
- `submodule.go`: Resolve pinned submodule graphs from host object stores for child-first publication.
- `submodule_test.go`: Tests pinned dependency publication independently of mutable checkout topology.
- `terminal_unix.go`: Detaches a child process from the server's controlling terminal on Unix hosts.
- `terminal_unix_test.go`: Tests that cancellation stops every process of a detached git command.
- `terminal_windows.go`: Leaves child processes attached to the server's console on Windows hosts.
