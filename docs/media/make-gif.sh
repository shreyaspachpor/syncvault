#!/bin/sh
# make-gif.sh <video-dir> [out.gif]: joins the Playwright videos (oldest first) into one optimized GIF.
# Needs ffmpeg. Record with: E2E_BASE_URL=... node web/scripts/record-demo.mjs <video-dir>
set -eu
dir=${1:?video dir}
out=${2:-docs/media/demo.gif}
list=$(mktemp)
for f in $(ls -tr "$dir"/*.webm); do echo "file '$(cygpath -m "$(realpath "$f")" 2>/dev/null || realpath "$f")'" >>"$list"; done
ffmpeg -y -loglevel error -f concat -safe 0 -i "$list" \
  -vf "fps=8,scale=800:-1:flags=lanczos,split[a][b];[a]palettegen=max_colors=96:stats_mode=diff[p];[b][p]paletteuse=dither=bayer:bayer_scale=5" "$out"
rm "$list"
ls -l "$out"
