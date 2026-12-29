#!/usr/bin/env bash
# Pins the Go module and the browser package to one Go Mode version, prints the release notes, and rebuilds dist.
#
# Usage: scripts/roll_gomode.sh <tag|commit>
#
# A release tag pins both to the tag. A commit pins Go to its pseudo-version
# and the browser package to the full commit hash. The script then prints the
# GitHub release notes of every release after the previous pin up to the new
# one, and the pending notes of an unreleased commit. It then tidies go.mod
# and go.sum. package.json and pnpm-lock.yaml are frontend build inputs, so it
# rebuilds backend/frontend/dist with make frontend-build. Last, it compiles
# the Go packages with their untagged tests and type-checks the TypeScript
# sources. A release that breaks the build or the types fails one of these
# steps until the upgrade steps the notes list are applied. No step detects a
# change in runtime behavior or configuration.
#
# Every step is idempotent, and the previous pin is the one in the go.mod of
# HEAD, so rerunning the script after a failure, or after applying upgrade
# steps, prints the same notes and finishes the remaining steps.
set -euo pipefail

if [ $# -ne 1 ] || [ -z "$1" ]; then
  echo "usage: $0 <tag|commit>" >&2
  exit 2
fi
readonly module=github.com/gomodedev/gomode
readonly package=@gomodedev/gomode
readonly repo=gomodedev/gomode

script_dir="$(CDPATH='' cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
readonly script_dir
cd -- "$script_dir/.."

committed_mod="$(git show HEAD:go.mod)"
readonly committed_mod
old="$(go mod edit -json <(printf '%s\n' "$committed_mod") |
  jq -r --arg m "$module" '.Require[] | select(.Path == $m) | .Version')"
readonly old
info="$(go mod download -json "$module@$1")"
readonly info
new="$(jq -r .Version <<<"$info")"
readonly new

# A pseudo-version has a pre-release suffix; pnpm then needs the commit.
if [[ "$new" == *-* ]]; then
  ref="$(jq -r .Origin.Hash <<<"$info")"
else
  ref="$new"
fi
readonly ref

go get "$module@$new"
pnpm pkg set "dependencies[\"$package\"]=github:$repo#$ref"
pnpm install --silent

# release_after <tag> <version> succeeds when release tag sorts after the
# version. A pseudo-version vX.Y.Z-0.… precedes vX.Y.Z, so it compares as the
# release before vX.Y.Z: every tag at or after vX.Y.Z is newer.
release_after() {
  local base="${2%%-*}"
  if [[ "$2" == *-* ]]; then
    [ "$(printf '%s\n%s\n' "$1" "$base" | sort -V | head -n1)" = "$base" ]
  else
    [ "$1" != "$base" ] && [ "$(printf '%s\n%s\n' "$1" "$base" | sort -V | tail -n1)" = "$1" ]
  fi
}

echo
echo "# Go Mode release notes from $old to $new"
releases="$(curl -fsS "https://api.github.com/repos/$repo/releases?per_page=100")"
readonly releases
while IFS= read -r tag; do
  if release_after "$tag" "$old" && ! release_after "$tag" "$new"; then
    echo
    echo "## $tag"
    echo
    jq -r --arg tag "$tag" '.[] | select(.tag_name == $tag) | .body' <<<"$releases"
  fi
done < <(jq -r '.[].tag_name | select(test("^v[0-9]+\\.[0-9]+\\.[0-9]+$"))' <<<"$releases" | sort -V)
if [[ "$new" == *-* ]]; then
  echo
  echo "## Pending at $ref"
  echo
  cat -- "$(jq -r .Dir <<<"$info")/RELEASE_NOTES.md"
fi

echo
echo "# Tidying go.mod"
if ! go mod tidy; then
  echo "go mod tidy failed; apply the upgrade steps above, then rerun this script." >&2
  exit 1
fi

echo
echo "# Rebuilding backend/frontend/dist"
if ! make frontend-build; then
  echo "make frontend-build failed; apply the upgrade steps above, then rerun this script." >&2
  exit 1
fi

echo
echo "# Checking Go compilation"
if ! go test -run='^$' ./...; then
  echo "Go compilation failed; apply the upgrade steps above, then rerun this script." >&2
  exit 1
fi

echo
echo "# Checking TypeScript types"
if ! pnpm exec tsc --noEmit -p tsconfig.json || ! pnpm exec tsc --noEmit -p e2e/tsconfig.json; then
  echo "TypeScript typecheck failed; apply the upgrade steps above, then rerun this script." >&2
  exit 1
fi
