# Go Backend Server and Agents

## Conventions

- Pass `context.Context` through all call chains.
- Use subtests (`t.Run`) to group related test cases under a single `Test*` function.
- Before changing a task's terminal state or a lifecycle lock, read the
  incarnation rules in the `taskmgr` package comment
  (`internal/task/taskmgr/manager.go`).
- Runtime code changes a task's lifecycle through `taskrun.Task.Transition`
  or a named entry point such as `GoLive` or `RuntimeExited`; the message fold
  alone sets running, waiting, asking, and has_plan. Tests reach a published
  state through `taskruntest.SetState`, or `setState` inside `taskrun`.

## Serialized Structures

- Define API request, response, and SSE DTOs in the newest
  `internal/server/api/vN` and follow
  [its dependency boundary](internal/server/api/AGENTS.md). Reuse those types
  rather than defining duplicate wire structures in handlers or services.
- Define caic-owned file, log, cache, and spool schemas in a versioned schema
  package beneath the owning component, such as `internal/taskslog/data/v4`,
  `internal/auth/data/v1`, or `internal/agent/data/harnesscache/v2`. Import it
  under a descriptive alias. A breaking change adds the next version under the
  [persisted data rules](../AGENTS.md#contract-changes). The
  process-lifetime spool in `internal/server/history/data` is never read
  across releases and stays unversioned.
- Keep schema definitions and serialization tags out of runtime implementation
  packages. This applies to private structs and temporary, rebuildable disk
  formats too. A type alias to a schema-owned type does not create a new schema.
- Keep processing, I/O, and conversions between runtime and serialized types in
  the owning implementation package. Schema packages must not depend on runtime
  implementation types; define the serialized representation in the schema
  package and convert explicitly at the boundary.

## API Verification

Any change to an API DTO, route, handler, or API conversion must run
`make verify` (which typechecks against the generated SDK) and
`make test-e2e` (which verifies the browser-facing API contract against the
fake backend).

## Package layering

Nest a package under the domain umbrella (`agent/`, `forge/`, `runtime/`,
`repo/`, `task/`) only when it builds on that umbrella's identity or
abstraction, not when it is merely related: `forge/github` implements `forge`.

Find a file by topic in the `AGENTS_INDEX.md` file indexes:
`git grep -n <keyword> -- 'backend/**/AGENTS_INDEX.md'`.
