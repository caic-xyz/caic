# API Data Transfer Objects

## Dependency Boundary

An `api/vN` package may import the standard library, this parent `api`
package, `github.com/maruel/ksid` for API IDs, and `apisdkgen` for SDK
metadata. It must not import domain, runtime, or other
application packages. Keep cross-layer contract checks in a dependent package,
not in `api/vN` tests.

## API Reachability

Generated SDK methods document the declared API surface; generation alone does
not make a route or symbol used. Treat an API as used only when the frontend
calls it or MCP exposes it. Tests and generated clients do not keep an otherwise
unreferenced API alive.

## Time Fields

API times are `apidto.Time` and durations are `apidto.Duration`. Do not use
`time.Time`, `time.Duration`, or a bare number for them. MCP payloads in
`mcpschema` use `time.Time`.
