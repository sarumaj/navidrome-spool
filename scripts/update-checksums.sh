#!/bin/sh
# SPDX-License-Identifier: GPL-3.0-or-later
# Writes the checksums of the downloads the Dockerfile pins (yt-dlp, deno) for the versions it
# names, from the files the projects publish with each release. Renovate raises the versions;
# the regenerate bot runs this on its branches (.forgejo/regenerate.yml). --check only reports.
set -eu
check=${1:-}
file=Dockerfile
arg() { sed -n "s/^ARG $1=//p" "$file"; }
ytdlp=$(arg YTDLP_VERSION)
deno=$(arg DENO_VERSION)
ytdlp_sum=$(curl -fsSL "https://github.com/yt-dlp/yt-dlp/releases/download/$ytdlp/SHA2-256SUMS" | awk '$2 == "yt-dlp" { print $1 }')
deno_amd64=$(curl -fsSL "https://github.com/denoland/deno/releases/download/$deno/deno-x86_64-unknown-linux-gnu.zip.sha256sum" | awk '{ print $1 }')
deno_arm64=$(curl -fsSL "https://github.com/denoland/deno/releases/download/$deno/deno-aarch64-unknown-linux-gnu.zip.sha256sum" | awk '{ print $1 }')
for sum in "$ytdlp_sum" "$deno_amd64" "$deno_arm64"; do
  printf '%s' "$sum" | grep -Eq '^[0-9a-f]{64}$' || { echo "a checksum could not be read" >&2; exit 1; }
done
new=$(sed -e "s/^ARG YTDLP_SHA256=.*/ARG YTDLP_SHA256=$ytdlp_sum/" \
  -e "s/^ARG DENO_AMD64_SHA256=.*/ARG DENO_AMD64_SHA256=$deno_amd64/" \
  -e "s/^ARG DENO_ARM64_SHA256=.*/ARG DENO_ARM64_SHA256=$deno_arm64/" "$file")
if [ "$check" = --check ]; then
  if [ "$new" != "$(cat "$file")" ]; then
    echo "The Dockerfile's checksums do not match its versions: run scripts/update-checksums.sh" >&2
    exit 1
  fi
  exit 0
fi
printf '%s\n' "$new" > "$file"
