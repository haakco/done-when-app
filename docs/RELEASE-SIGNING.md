# Client Release Signing

Every downloadable Done When client ships from
[`.github/workflows/client-release.yml`](../.github/workflows/client-release.yml). The tag decides what is released:

| Tag | Publishes | Secrets it needs |
| --- | --- | --- |
| `cli-v<version>` | Terminal client; keeps the desktop installers that are live | The two `CUSTD_DEPLOY_*` secrets |
| `v<version>` or `client-v<version>` | Terminal client and signed desktop installers | All secrets below |

Custd serves **one** manifest per host (max **64 files**, **512 MiB**), and a publish replaces all of it. A `cli-v*`
release therefore downloads the live desktop installers, checks their size and SHA-256 against the live manifest, and
publishes them again. If any of them cannot be read exactly, nothing is published.

| Path in manifest | Artifacts |
| --- | --- |
| `linux/x86_64/` | CLI `.tar.gz`, desktop `.deb` and `.AppImage` |
| `linux/arm64/` | CLI `.tar.gz` |
| `darwin/arm64/` | CLI `.tar.gz`, desktop `.dmg` |
| `darwin/x86_64/` | CLI `.tar.gz` |
| `windows/x86_64/` | CLI `.zip`, desktop `.msi` and `-setup.exe` |

The Swift app in `apps/macos` is not part of a release.

## Checks before anything is built

The `prepare` job runs `scripts/client-release.ts` and stops the release unless:

- the tag version equals the version in `cli/Cargo.toml`
- the tagged commit is on `origin/main`
- the newest `gate` check of that commit is green
- the secrets for that kind of release are set. Half a certificate set also stops a `cli-v*` release.

## Required GitHub Actions secrets

| Secret | Contents |
| --- | --- |
| `CUSTD_DEPLOY_CLIENT_ID` | Custd OAuth2 client ID with `apps.releases.write` scope |
| `CUSTD_DEPLOY_CLIENT_SECRET` | Custd OAuth2 client secret |
| `APPLE_CERTIFICATE` | Base64-encoded `.p12` Developer ID Application certificate (`openssl base64 -A -in cert.p12`) |
| `APPLE_CERTIFICATE_PASSWORD` | Password protecting the `.p12` file |
| `APPLE_SIGNING_IDENTITY` | Exact identity string, e.g. `Developer ID Application: Example Ltd (TEAMID)` |
| `APPLE_API_KEY` | App Store Connect API private key (`.p8`), raw PEM **or** base64-encoded |
| `APPLE_API_KEY_ID` | App Store Connect API Key ID (e.g. `2X94YYNSXR`) |
| `APPLE_API_ISSUER` | App Store Connect Issuer ID (UUID) |
| `WINDOWS_CERTIFICATE` | Base64-encoded Authenticode code-signing `.pfx` |
| `WINDOWS_CERTIFICATE_PASSWORD` | Password protecting the `.pfx` file |

### Apple env var mapping inside `client-release.yml`

Tauri's CLI expects `APPLE_API_KEY` to contain the **Key ID** and `APPLE_API_KEY_PATH` to point to the `.p8` file. The
workflow writes `secrets.APPLE_API_KEY` to a `chmod 600` temp file and sets:

- `APPLE_API_KEY=${{ secrets.APPLE_API_KEY_ID }}`
- `APPLE_API_ISSUER=${{ secrets.APPLE_API_ISSUER }}`
- `APPLE_API_KEY_PATH=$RUNNER_TEMP/AuthKey_<KEY_ID>.p8`

### Windows signing inside `client-release.yml`

On `windows-latest` tag pushes, the workflow imports `WINDOWS_CERTIFICATE` into
`Cert:\CurrentUser\My` and passes its thumbprint to Tauri via a temporary `--config` overlay
(`bundle.windows.certificateThumbprint`, `digestAlgorithm: "sha256"`,
`timestampUrl: "http://timestamp.digicert.com"`). The password is never passed on a command line or
written to `tauri.conf.json`. The temporary `.pfx` is deleted in `if: always()`.

### CLI binary signing inside `client-release.yml`

- **Windows** (`done-when.exe`): `signtool sign` with SHA-256 and a timestamp, then `signtool verify /pa /v`.
- **macOS** (`done-when`, both architectures): `codesign --options runtime --timestamp`, then `codesign --verify --strict`.

A `cli-v*` release signs on each system whose certificate secrets are set and ships unsigned binaries on the others.
Browsers, SmartScreen and Gatekeeper may then warn about the download. Temporary keychains, certificate and `.p8` key
files, and the imported Windows certificate are removed in `if: always()` steps.

## Running builds

### Terminal client only

1. Set the new version in `cli/Cargo.toml`, run `cargo check -p done-when` so `Cargo.lock` follows, and merge to `main`.
2. Wait for the `gate` check of that commit on `main` to pass.
3. Tag that commit:

   ```bash
   git fetch origin
   git tag cli-v0.4.0 origin/main
   git push origin cli-v0.4.0
   ```

4. Check that `https://done-when.custd.dev/downloads/manifest.json` shows the new version.

### Terminal client and desktop installers

The same steps with the tag `v0.4.0`.

### Unsigned test build (never published)

```bash
gh workflow run client-release.yml -f version=0.4.0-rc.1
```

The files are GitHub Actions artifacts of that run (`cli-*`, `desktop-ubuntu-latest`, `desktop-macos-15`,
`desktop-windows-latest`).
