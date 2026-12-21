# Meeting HUD month-view icon

The calendar fills the 1024 × 1024 icon canvas. Its day grid and selected day provide detail behind the glass objects for refraction.

The native document is [`../MeetingHUD.icon`](../MeetingHUD.icon). Rebuild its assets and the current flat previews with [`../../Scripts/build-icon-layers.sh`](../../Scripts/build-icon-layers.sh). The earlier [`../IconPreviewV2/MeetingHUD-Composer-Default.png`](../IconPreviewV2/MeetingHUD-Composer-Default.png) was exported directly from Icon Composer before the current placement and colour changes; export it again to inspect the current native refraction.

To revise it, use these source files in order:

1. `01-calendar-face.svg` — bottom group, Liquid Glass effects off.
2. `02-glass-reticle.svg` — top glass group. Its four brackets are filled shapes at 55% opacity, positioned over the highlighted day in the upper right.
3. `03-glass-rail.svg` — same top glass group. Each segment is a filled capsule; the first three are green and the fourth is amber.

The `PNG/` directory contains equivalent full-canvas files. The saved Glass HUD group uses **individual** glass objects, 65% refraction strength, 42.5% height, and 30% translucency. The reticle's source alpha further reduces its visual weight so calendar lines show through. Preview at Dock size before changing those values.

The build script renders the three SVGs and copies the PNGs into `../MeetingHUD.icon/Assets/`. The `.icon` package keeps the native glass settings in `icon.json`; a static composite does not reproduce its refractive preview.

On this machine, Icon Composer's file dialogs left Open and Save disabled for files under `~/Documents` and `~/Desktop`. The same PNGs imported normally from `/tmp/meeting-hud-icon-composer`, where `MeetingHUD.icon` was saved before being copied into this project. Stage revised artwork outside those protected folders if this happens again.

`../IconPreviewV2/month-view-glass-study.png` is a static study of the intended refractive look. It does not use Apple's dynamic Liquid Glass renderer.
