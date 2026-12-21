# Meeting HUD Icon Composer artwork

All four SVGs use the same 1024 × 1024 canvas. Import them into Icon Composer in numeric order.

1. Set the canvas background to `#0d1117`.
2. Keep `01-calendar.svg` in a bottom group with Liquid Glass disabled, so the outline stays crisp.
3. Put `02-glass-plate.svg`, `03-reticle.svg`, and `04-pacing-rail.svg` in one group above it. Enable Liquid Glass for this group. Use restrained translucency, a light specular edge, and modest refraction so the calendar remains legible.
4. Check the macOS default and dark appearances at Dock size before saving `MeetingHUD.icon`.

The PNGs in `../IconPreview/` are flat composition checks; they do not show Icon Composer's dynamic glass material.
