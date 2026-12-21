#!/bin/bash
set -euo pipefail

script_dir="$(CDPATH= cd "$(dirname "$0")" && pwd -P)"
resources="$script_dir/../Resources"
sources="$resources/IconLayersV2"
pngs="$sources/PNG"
assets="$resources/MeetingHUD.icon/Assets"
previews="$resources/IconPreviewV2"

command -v rsvg-convert >/dev/null || { echo 'rsvg-convert is required' >&2; exit 1; }
command -v magick >/dev/null || { echo 'ImageMagick is required' >&2; exit 1; }

mkdir -p "$pngs" "$assets" "$previews"
for layer in 01-calendar-face 02-glass-reticle 03-glass-rail; do
    rsvg-convert -w 1024 -h 1024 -o "$pngs/$layer.png" "$sources/$layer.svg"
    cp "$pngs/$layer.png" "$assets/$layer.png"
done

magick "$pngs/01-calendar-face.png" "$pngs/02-glass-reticle.png" \
    -compose over -composite "$pngs/03-glass-rail.png" \
    -compose over -composite "$previews/month-view-flat.png"
magick "$previews/month-view-flat.png" -resize 64x64 "$previews/month-view-flat-64.png"

echo "Updated MeetingHUD.icon layers and flat previews"
