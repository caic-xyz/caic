#!/usr/bin/env -S -i PATH=${PATH} HOME=${HOME} /bin/bash
# Copyright 2026 Marc-Antoine Ruel. All rights reserved.
# Use of this source code is governed under the Apache License, Version 2.0
# that can be found in the LICENSE file.

# Package caic, its embedded frontend and service templates for standalone installations, with their checksums.
# shellcheck shell=bash
set -euo pipefail

if [[ $# != 3 || ! $1 =~ ^v[0-9A-Za-z.-]+$ || ! $2 =~ ^[0-9a-f]{40}$ ]]; then
  echo 'Usage: scripts/package_release.sh VERSION FULL_COMMIT NEW_OUTPUT_DIR' >&2
  exit 1
fi
version=$1
commit=$2
# Ubuntu's llvm-N packages install llvm-lipo only under their versioned
# directories. GitHub's Ubuntu runners preinstall several through clang-N, so
# use the newest one when none is on PATH; any version merges Mach-O files.
if ! command -v llvm-lipo >/dev/null; then
  lipo=$(printf '%s\n' /usr/lib/llvm-*/bin/llvm-lipo | sort -V | tail -n 1)
  if [[ -x $lipo ]]; then
    PATH=${lipo%/llvm-lipo}:$PATH
  fi
fi
for tool in go git jq llvm-lipo tar gzip sha256sum zip; do
  command -v "$tool" >/dev/null || {
    echo "Missing release tool: $tool" >&2
    exit 1
  }
done
output=$(realpath -m -- "$3")
if [[ -e $output || -L $output ]]; then
  echo "Output already exists: $output" >&2
  exit 1
fi

# Keep the release archives and supported CPUs independent of local build preferences.
export GOENV=off GOWORK=off CGO_ENABLED=0 TZ=UTC
export GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null
work=$(mktemp -d -- "$(dirname -- "$output")/.caic-release.XXXXXXXX")
trap 'rm -rf -- "$work"' EXIT

# Go derives the binary version from a tag in this private clone.
git clone --quiet --no-checkout --no-tags . "$work/src"
cd -- "$work/src"
git checkout --quiet --detach "$commit"
git tag -- "$version" HEAD
timestamp=$(git show -s --format=%ct HEAD)

for platform in linux_amd64 linux_arm64 darwin_amd64 darwin_arm64 windows_amd64; do
  binary="$work/$platform"
  GOOS=${platform%_*} GOARCH=${platform#*_} go build -mod=readonly -trimpath -buildvcs=true -ldflags='-s -w' -o "$binary" ./backend/cmd/caic
  go version -m -json "$binary" | jq -e --arg version "$version" --arg commit "$commit" '
    (.Settings | map({key: .Key, value: .Value}) | from_entries) as $settings |
    .Main.Version == $version and $settings["vcs.revision"] == $commit and $settings["vcs.modified"] == "false"
  ' >/dev/null
done
llvm-lipo -create "$work/darwin_amd64" "$work/darwin_arm64" -output "$work/darwin_all"

mkdir -p "$work/archive/contrib" "$work/assets"
for template in config.toml caic.service com.fghbuild.caic.plist; do
  if [[ -L contrib || -L contrib/$template ]]; then
    echo "Release templates must be regular files in contrib/: $template" >&2
    exit 1
  fi
  install -m 644 "contrib/$template" "$work/archive/contrib/"
done
cd -- "$work/archive"
prefix="$work/assets/caic_${version#v}"
for platform in darwin_all linux_amd64 linux_arm64; do
  service=contrib/caic.service
  if [[ $platform == darwin_all ]]; then service=contrib/com.fghbuild.caic.plist; fi
  install -m 755 "$work/$platform" caic
  tar --mtime="@$timestamp" --owner=0 --group=0 --numeric-owner -cf - "$service" contrib/config.toml caic |
    gzip -n >"${prefix}_$platform.tar.gz"
done
install -m 755 "$work/windows_amd64" caic.exe
touch -d "@$timestamp" contrib/config.toml caic.exe
zip -Xq "${prefix}_windows_amd64.zip" contrib/config.toml caic.exe
# List each expected download so that a missing one fails the release.
cd -- "$work/assets"
sha256sum -- "caic_${version#v}"_{darwin_all,linux_amd64,linux_arm64}.tar.gz "caic_${version#v}_windows_amd64.zip" >checksums.txt
mv -T -- "$work/assets" "$output"
