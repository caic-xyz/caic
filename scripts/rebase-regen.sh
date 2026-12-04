#!/bin/bash
# Rebases while automatically regenerating conflicting or stale frontend dist, CSS module types, and SDK files.

set -euo pipefail

script_dir="$(CDPATH='' cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
readonly script_dir
repo_root="$(CDPATH='' cd -- "$script_dir/.." && pwd)"
readonly repo_root
readonly sdk_dir="sdk/caic"

cd -- "$repo_root"

git_dir="$(git rev-parse --git-dir)"
readonly git_dir

rebase_in_progress() {
  [[ -d "$git_dir/rebase-merge" || -d "$git_dir/rebase-apply" ]]
}

touches_frontend() {
  local path
  for path in "$@"; do
    case "$path" in
    frontend/* | backend/frontend/dist/* | "$sdk_dir"/* | package.json | pnpm-lock.yaml | vite.config.ts)
      return 0
      ;;
    esac
  done
  return 1
}

aborting=false
for arg in "$@"; do
  if [[ "$arg" == --abort || "$arg" == --quit ]]; then
    aborting=true
    break
  fi
done

was_rebasing=false
if rebase_in_progress; then
  was_rebasing=true
fi
before_head="$(git rev-parse --verify HEAD 2>/dev/null || true)"
readonly before_head

status=0
git rebase "$@" || status=$?

while ((status != 0)); do
  if ! rebase_in_progress; then
    exit "$status"
  fi

  mapfile -t unmerged < <(git diff --name-only --diff-filter=U)
  if ((${#unmerged[@]} == 0)); then
    exit "$status"
  fi

  has_dist_or_sdk=false
  css_dts_paths=()
  non_generated=()
  for path in "${unmerged[@]}"; do
    if [[ "$path" == backend/frontend/dist/* || "$path" == "$sdk_dir"/* ]]; then
      has_dist_or_sdk=true
    elif [[ "$path" == frontend/src/*.module.css.d.ts ]]; then
      css_dts_paths+=("$path")
    else
      non_generated+=("$path")
    fi
  done

  if ((${#non_generated[@]} > 0)); then
    printf 'rebase-regen: non-generated conflicts remain; resolve them, then run '\''git rbr --continue'\''\n' >&2
    exit "$status"
  fi

  printf 'rebase-regen: regenerating conflicting generated files...\n' >&2
  if ((${#css_dts_paths[@]} > 0)); then
    pnpm --silent exec node scripts/css_module_types.mjs --source-path frontend/src --write
    git add -- "${css_dts_paths[@]}"
  fi
  if "$has_dist_or_sdk"; then
    rm -f backend/frontend/dist/.vite/bundle.sha256
    make frontend-build
    git add -A -- backend/frontend/dist "$sdk_dir"
  fi

  status=0
  GIT_EDITOR=true git rebase --continue || status=$?
done

if "$aborting" || [[ -z "$before_head" ]]; then
  exit 0
fi

after_head="$(git rev-parse --verify HEAD 2>/dev/null || true)"
if [[ -z "$after_head" || "$before_head" == "$after_head" ]]; then
  exit 0
fi
if ! "$was_rebasing" && git merge-base --is-ancestor "$before_head" "$after_head"; then
  exit 0
fi

mapfile -t changed < <(
  git diff --name-only "$before_head" "$after_head"
  git diff-tree --no-commit-id --name-only -r HEAD
)
if touches_frontend "${changed[@]}"; then
  if ! pnpm --silent exec node scripts/frontend_bundle.ts --check >/dev/null 2>&1; then
    printf 'rebase-regen: bundle stale after rebase; rebuilding...\n' >&2
    make frontend-build
    if [[ -n "$(git status --porcelain -- backend/frontend/dist "$sdk_dir")" ]]; then
      git add -A -- backend/frontend/dist "$sdk_dir"
      git commit --amend --no-edit
    fi
  fi
fi
