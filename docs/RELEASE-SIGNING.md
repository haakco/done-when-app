# Client Release Signing

All downloadable Done When clients ship from one GitHub Actions workflow:
[`.github/workflows/client-release.yml`](../.github/workflows/client-release.yml).

## Why one workflow ships CLI + desktop + Swift together

Custd `app-delivery` serves **one** latest verified `app_client_releases` manifest per host
(max **64 files**, **512 MiB** total). Publishing desktop installers in a separate release from the
CLI would overwrite the manifest and hide the CLI binaries from
`https://done-when.custd.dev/downloads`.

Tag pushes (`v*`, `client-v*`, `cli-v*`) therefore publish a single combined manifest:

| Path in manifest | Artifacts |
| --- | --- |
| `linux/x86_64/` | CLI `.tar.gz`, desktop `.deb` and `.AppImage` |
| `linux/arm64/` | CLI `.tar.gz` |
| `darwin/arm64/` | CLI `.tar.gz`, desktop `.dmg`, Swift `MeetingHUD.app` `.zip` (when `apps/macos` exists) |
| `darwin/x86_64/` | CLI `.tar.gz` |
| `windows/x86_64/` | CLI `.zip`, desktop `.msi` and `-setup.exe` |

> **Note:** On `cli-v*` tags only the 5 CLI targets run and publish (desktop and Swift are skipped).
> Avoid `cli-v*` once desktop installers are live unless you intend to replace `/downloads` with a
> CLI-only manifest.

## Required GitHub Actions secrets

The `prepare` job fails closed before any build runs on a tag push if required secrets are missing.

| Secret | Scope | Contents |
| --- | --- | --- |
| `CUSTD_DEPLOY_CLIENT_ID` | All tag pushes | Custd OAuth2 client ID with `apps.releases.write` scope |
| `CUSTD_DEPLOY_CLIENT_SECRET` | All tag pushes | Custd OAuth2 client secret |
| `APPLE_CERTIFICATE` | `v*`, `client-v*` | Base64-encoded `.p12` Developer ID Application certificate (`openssl base64 -A -in cert.p12`) |
| `APPLE_CERTIFICATE_PASSWORD` | `v*`, `client-v*` | Password protecting the `.p12` file |
| `APPLE_SIGNING_IDENTITY` | `v*`, `client-v*` | Exact identity string, e.g. `Developer ID Application: Example Ltd (TEAMID)` |
| `APPLE_API_KEY` | `v*`, `client-v*` | App Store Connect API private key (`.p8`), raw PEM **or** base64-encoded |
| `APPLE_API_KEY_ID` | `v*`, `client-v*` | App Store Connect API Key ID (e.g. `2X94YYNSXR`) |
| `APPLE_API_ISSUER` | `v*`, `client-v*` | App Store Connect Issuer ID (UUID) |
| `WINDOWS_CERTIFICATE` | `v*`, `client-v*` | Base64-encoded Authenticode code-signing `.pfx` |
| `WINDOWS_CERTIFICATE_PASSWORD` | `v*`, `client-v*` | Password protecting the `.pfx` file |

### Apple env var mapping inside `client-release.yml`

- **Tauri v2 desktop job** (`apps/desktop`): Tauri's CLI expects `APPLE_API_KEY` to contain the
  **Key ID** and `APPLE_API_KEY_PATH` to point to the `.p8` file. The workflow writes
  `secrets.APPLE_API_KEY` to a `chmod 600` temp file and sets:
  - `APPLE_API_KEY=${{ secrets.APPLE_API_KEY_ID }}`
  - `APPLE_API_ISSUER=${{ secrets.APPLE_API_ISSUER }}`
  - `APPLE_API_KEY_PATH=$RUNNER_TEMP/AuthKey_<KEY_ID>.p8`
- **Swift macOS job** (`apps/macos/Scripts/bundle.sh`): consumes `MACOS_SIGN_IDENTITY`,
  `APPLE_API_KEY_PATH`, `APPLE_API_KEY_ID`, and `APPLE_API_ISSUER` directly for hardened-runtime
  signing, `notarytool submit --wait`, and `stapler staple`.
  - Temporary keychains, `.p12` files, and `.p8` files are removed in `if: always()` cleanup steps.
  - Because `bundle.sh` runs `swift build` for the host architecture on `macos-15`, the archive is
    `darwin-arm64.zip` (not universal).

### Windows signing inside `client-release.yml`

On `windows-latest` tag pushes, the workflow imports `WINDOWS_CERTIFICATE` into
`Cert:\CurrentUser\My` and passes its thumbprint to Tauri via a temporary `--config` overlay
(`bundle.windows.certificateThumbprint`, `digestAlgorithm: "sha256"`,
`timestampUrl: "http://timestamp.digicert.com"`). The password is never passed on a command line or
written to `tauri.conf.json`. The temporary `.pfx` is deleted in `if: always()`.

### CLI binary signing inside `client-release.yml`

Signed `v*` and `client-v*` releases also code-sign the standalone CLI binaries before archiving
(preventing Google Safe Browsing, Windows SmartScreen, and macOS Gatekeeper download warnings):

- **Windows** (`done-when.exe`): signed with `signtool sign /fd SHA256 /tr http://timestamp.digicert.com /td SHA256 /sha1 <thumbprint>` and verified with `signtool verify /pa /v` before zipping.
- **macOS** (`done-when`, both `aarch64-apple-darwin` and `x86_64-apple-darwin`): signed with `codesign --force --options runtime --timestamp --sign "$APPLE_SIGNING_IDENTITY"` and verified with `codesign --verify --strict` before tarring.

On `cli-v*` tags, CLI signing runs when the corresponding Apple (`APPLE_CERTIFICATE`,
`APPLE_CERTIFICATE_PASSWORD`, `APPLE_SIGNING_IDENTITY`) or Windows (`WINDOWS_CERTIFICATE`,
`WINDOWS_CERTIFICATE_PASSWORD`) secrets are configured, and is skipped otherwise so CLI-only
releases remain usable before certificates exist. Temporary keychains, `.p12`/`.pfx` files, and the
imported Windows CLI certificate are removed in `if: always()` cleanup steps.

## Running builds

### Unsigned 3-OS test build (never publishes to `/downloads`)

```bash
gh workflow run client-release.yml -f version=0.4.0-rc.1
# Skip Swift macOS app if testing only CLI + Tauri desktop:
gh workflow run client-release.yml -f version=0.4.0-rc.1 -f include_macos_swift=false
```

Downloads are available on the workflow run summary as GitHub Actions artifacts (`cli-*`,
`desktop-ubuntu-latest`, `desktop-macos-15`, `desktop-windows-latest`, `macos-swift`). The Swift
archive is ad-hoc signed and suffixed `-darwin-unsigned.zip`.

### Signed release published to `/downloads`

```bash
git tag v0.4.0
git push origin v0.4.0
```

`client-v0.4.0` behaves identically to `v0.4.0`. Ensure the workspace version in `Cargo.toml`
matches the tag; the CLI smoke test asserts `done-when --version` equals the stripped tag version
on tag pushes.

### CLI-only release

```bash
git tag cli-v0.4.0
git push origin cli-v0.4.0
```
