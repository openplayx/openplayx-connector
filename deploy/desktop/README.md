# Connector Bridge identity

`connector-logo.svg` is the editable master for the teal Bridge mark selected from the Connector logo concepts on 2026-11-29. Its two mirrored endpoints and central channel preserve the OpenPlayX X silhouette while distinguishing the Connector from the orange player.

Run `swift scripts/generate-icons.swift` from the repository root on macOS to regenerate:

- `app_icon.png`: 1024-pixel flat charcoal/teal icon.
- `AppIcon.icns`: macOS icon with standard and Retina sizes and transparent rounded outer margins.
- `app_icon.ico`: Windows icon with 16, 24, 32, 48, 64, 128 and 256-pixel frames.
- `src/web/connector-logo.svg` and `connector-icon.svg`: local manager identity and browser icon.

The website uses matching copies in `public/assets/connector-{logo.svg,icon.svg,icon.png}` in the `openplayx/web` repository. The concept board and all three original options are retained in `design/assets/connector-logo/` in the workspace. The production mark is a clean vector redraw of the selected generated concept.
