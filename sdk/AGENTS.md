# SDKs

## Generated API SDKs

Do not edit generated SDK files directly. Update the source declarations and
run `make fix`.

- `caic/`: generated from every `backend/internal/server/api/vN` package.

Do not add Go Mode, MCP, voice gateway, OAuth, or Halo SDKs, or the Android
Gradle workspace, here; change them in the standalone
`github.com/gomodedev/gomode` repository.

The generator owns each complete SDK package directory, including TypeScript,
Kotlin, Swift, versioned `API.v*.md` references, package manifests, and cache
ignores. Keep handwritten files outside those generated directories. Run the
generator instead of editing manifests when their layout changes.
