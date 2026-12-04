#!/bin/bash
# Rebases while automatically regenerating conflicting frontend dist, CSS module types, and SDK files.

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
    node scripts/css_module_types.mjs --source-path frontend/src --write
    git add -- "${css_dts_paths[@]}"
  fi
  if "$has_dist_or_sdk"; then
    rm -f backend/frontend/dist/.vite/bundle.sha256 backend/frontend/dist/index.html.br
    make frontend-build
    git add -A -- backend/frontend/dist "$sdk_dir"
  fi

  status=0
  GIT_EDITOR=true git rebase --continue || status=$?
done
