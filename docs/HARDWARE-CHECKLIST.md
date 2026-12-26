# Hardware Verification Checklist (Tim & Carl)

Run against a signed (or `workflow_dispatch` unsigned) build from `client-release.yml`.
Mark each item `[x]` with date/OS version when verified, or note the failing behavior.

**Build / commit:** `________________`  **Tester:** `________________`  **Date:** `________________`

## K2 — Core HUD flow, keyboard safety & accessibility

Verify on each OS: sign in, open library, run a meeting, verify shortcuts are **suppressed while
typing** in text fields, and check screen-reader focus/labels.

| Check | macOS | Windows 11 | Linux X11 | Linux Wayland |
| --- | :---: | :---: | :---: | :---: |
| Sign in via OAuth callback (`donewhen://`) & load library | [ ] | [ ] | [ ] | [ ] |
| Open meeting & advance through agenda/run state | [ ] | [ ] | [ ] | [ ] |
| Global/HUD shortcuts ignored while focus is in text input/textarea | [ ] | [ ] | [ ] | [ ] |
| Screen reader announces controls, state changes, and errors (VoiceOver / Narrator / Orca) | [ ] | [ ] | [ ] | [ ] |

## Install and signing

The signature rows need a signed `v*` release; an unsigned test build is expected to warn.

| Check | macOS | Windows 11 | Linux X11 | Linux Wayland |
| --- | :---: | :---: | :---: | :---: |
| Installer from `/downloads` installs and the app starts (`.dmg`, `.msi`, `-setup.exe`, `.deb`, `.AppImage`) | [ ] | [ ] | [ ] | [ ] |
| No Gatekeeper or SmartScreen block on a freshly downloaded installer | [ ] | [ ] | N/A | N/A |
| Signature is valid: `spctl -a -vv "/Applications/Done When.app"` says `Notarized Developer ID`; Windows file properties name the publisher | [ ] | [ ] | N/A | N/A |
| Installing a newer version over an older one keeps the sign-in, settings and unsent changes | [ ] | [ ] | [ ] | [ ] |
| Uninstalling removes the app | [ ] | [ ] | [ ] | [ ] |
| Downloaded terminal client runs: `done-when --version` | [ ] | [ ] | [ ] | [ ] |

## Desktop shell — sign-in, links, files and actions

| Check | macOS | Windows 11 | Linux X11 | Linux Wayland |
| --- | :---: | :---: | :---: | :---: |
| Every "Sign in" opens the system browser; the app window never leaves Done When | [ ] | [ ] | [ ] | [ ] |
| Work made signed out is in the account after sign-in, or is offered as "N changes without an account" and moves only when confirmed | [ ] | [ ] | [ ] | [ ] |
| "Sign out" with unsent changes says how many would be lost, and Cancel keeps them | [ ] | [ ] | [ ] | [ ] |
| Switching server shows none of the other server's meetings or links | [ ] | [ ] | [ ] | [ ] |
| Copied share links open in a normal browser | [ ] | [ ] | [ ] | [ ] |
| CSV, Excel, YAML and summary files are where the message says; a second save keeps the first | [ ] | [ ] | [ ] | [ ] |
| Cut, copy, paste and select all work from the keyboard in every text field | [ ] | [ ] | [ ] | [ ] |
| Click-through off by shortcut also clears the checkbox | [ ] | [ ] | [ ] | [ ] |
| A slow action leaves the window usable; "Always allow" on a command with spaces runs it next time | [ ] | [ ] | [ ] | [ ] |

## K4a — HUD window behavior, persistence & Wayland limits

Verify live appearance controls over another active app window.

| Check | macOS | Windows 11 | Linux X11 | Linux Wayland |
| --- | :---: | :---: | :---: | :---: |
| Live opacity adjustment visible over another app | [ ] | [ ] | [ ] | [ ] |
| Live tint/colour adjustment visible over another app | [ ] | [ ] | [ ] | [ ] |
| Always-on-top keeps HUD above another focused app | [ ] | [ ] | [ ] | N/A |
| Right-quarter snap positions and resizes cleanly | [ ] | [ ] | [ ] | N/A |
| Window position, opacity, colour, and pin state persist across restart | [ ] | [ ] | [ ] | [ ] |
| Reset restores default appearance and window geometry | [ ] | [ ] | [ ] | [ ] |
| Wayland disables unsupported controls with clear reason text | N/A | N/A | N/A | [ ] |

## K4c / L5 — Realtime sync, offline resync & polling fallback

| Check | macOS | Windows 11 | Linux X11 | Linux Wayland |
| --- | :---: | :---: | :---: | :---: |
| Remote edit pushes to open HUD in `< 2s` | [ ] | [ ] | [ ] | [ ] |
| Go offline, make edit, reconnect -> state resyncs cleanly | [ ] | [ ] | [ ] | [ ] |
| With realtime blocked/disconnected, polling fallback keeps HUD fresh | [ ] | [ ] | [ ] | [ ] |

## M3 — Swift macOS app (`apps/macos`) session revocation *(if kept)*

- [ ] **macOS:** Revoke session on server; `Done When Meetings` (`co.haak.donewhen.macos`) detects
  revocation, clears local session cleanly, and prompts to sign in again without crashing or looping.

## K7 — Sign-off to retire `apps/macos`

- [ ] **Carl sign-off:** Confirm Tauri desktop meets all macOS meeting HUD needs above and approve
  retiring `apps/macos`.
  - Signed: `________________`  Date: `________________`
  - Notes / blockers: `________________________________________________________`
