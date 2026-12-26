# Done When

[Done When](https://done-when.custd.dev) tracks progress towards a target, forecasts completion dates, simulates uncertain cost/effort models, coordinates dependency plans, and runs timed meetings with live pacing.

## Architecture

| Component | Path | Stack |
| --- | --- | --- |
| Web app & prerendered marketing pages | `src/`, `public/`, `scripts/prerender.tsx` | React 19, TypeScript, Vite, TanStack Query |
| Hybrid SSR server & `/api/v1/*` proxy | `scripts/ssr-server.mjs`, `src/entry-server.tsx` | Node.js 26 |
| Backend API server | `server/` (`server/openapi.yaml`) | Go 1.27, PostgreSQL 18 |
| Cross-platform desktop app | `apps/desktop/` | Tauri v2 (Linux, macOS, Windows) |
| Native macOS Meeting HUD | `apps/macos/` | Swift 6 / SwiftUI |
| Terminal client, TUI & MCP server | `cli/`, `client/`, `core/` | Rust |

## Backend Server (`server/`)

The Go server (`server/cmd/server`) serves both the `/api/v1/app/*` item/forecast/model/plan/alert API and the `/api/v1/*` Meeting HUD API, backed by PostgreSQL 18. The complete HTTP contract lives in [`server/openapi.yaml`](server/openapi.yaml).

### Run locally with Docker Compose

```sh
docker compose -f server/docker-compose.yml up --build
```

This starts PostgreSQL 18 on `127.0.0.1:5439` and `done-when-server` on `http://127.0.0.1:8080` with `RUN_MIGRATIONS_ON_START=true`.

### Server subcommands and environment

```sh
cd server
go run ./cmd/server migrate                    # Apply embedded SQL migrations and exit
go run ./cmd/server serve                      # Run the HTTP API server (default)
go run ./cmd/server expire                     # Purge idle items and idle anonymous meetings once and exit
go run ./cmd/server prune-anonymous-meetings --title-prefix "Review " --dry-run  # Preview or remove matching anonymous meetings
```

Key environment variables:
- `DATABASE_URL` (required) — PostgreSQL connection URI
- `PORT` (default `8080`) — HTTP listen port
- `RUN_MIGRATIONS_ON_START` (default `false`) — run migrations before accepting traffic
- `MEETING_LINK_IDLE_EXPIRY_SECONDS` (default `7776000` / 90 days) — idle expiry for anonymous link-owned meetings (`owner_kind = 'link'`); signed-in account meetings never expire
- `CUSTD_ISSUER` / `CUSTD_ENVIRONMENT_ID` / `CUSTD_AUTH_AUDIENCES` — optional JWT account verification

Health probes: `GET /healthz` (liveness) and `GET /readyz` (PostgreSQL readiness).

## Web App & Hybrid SSR Server

```sh
pnpm install --frozen-lockfile
pnpm dev          # Vite dev server
pnpm typecheck    # TypeScript check
pnpm lint         # ESLint
pnpm test         # Vitest unit + SSR tests
pnpm build        # Client bundle + 7 prerendered public routes + sitemap.xml + dist/ssr/entry-server.js
```

### Run the SSR server locally

`scripts/ssr-server.mjs` serves the 7 prerendered public routes and `sitemap.xml` directly from `dist/`, renders dynamic app routes (`/mine`, `/meet`, `/meet/*`, `/edit/*`, `/new/*`, `/c/*`, `/p/*`, `/m/*`, `/d/*`, `/plan/*`, `/embed/model/*`) via `dist/ssr/entry-server.js`, proxies `/api/v1/*` to the Go server, exposes `GET /healthz`, and enforces `X-Robots-Tag: noindex`, `Referrer-Policy: no-referrer`, `X-Content-Type-Options: nosniff`, and `X-Frame-Options: DENY` (relaxed only on `/embed/model/*`).

```sh
pnpm build
PORT=4174 DIST_DIR=dist DONE_WHEN_API_ORIGIN=http://127.0.0.1:8080 node scripts/ssr-server.mjs
```

### Browser E2E tests

```sh
pnpm test:e2e                                                       # Mocked Playwright suite
DONE_WHEN_REAL_SERVER_URL=http://127.0.0.1:8080 pnpm exec playwright test e2e/real-server.spec.ts
```

When `DONE_WHEN_REAL_SERVER_URL` points at a running Go server + Postgres (or a running SSR/hosted URL), `e2e/real-server.spec.ts` exercises the full counter forecasting journey and meeting HUD lifecycle with zero API mocks.

## Desktop Apps (`apps/`)

- **Tauri desktop (`apps/desktop/`):** wraps the web UI with desktop session management and system integration across Linux (`.deb`, `.AppImage`), macOS (`.dmg`), and Windows (`.msi`, `-setup.exe`).
  ```sh
  cargo test -p done-when-desktop-logic
  cargo test --manifest-path apps/desktop/src-tauri/Cargo.toml
  ```
- **Native macOS Meeting HUD (`apps/macos/`):** Swift 6 native HUD tested against shared cross-platform fixtures (`fixtures/meeting-hud/`).
  ```sh
  cd apps/macos && MEETING_HUD_FIXTURES_DIR=../../fixtures/meeting-hud swift test
  ```

A `cli-v<version>` tag publishes the terminal client to Custd `/downloads`; a `v<version>` tag also publishes signed desktop installers. Both run `.github/workflows/client-release.yml` (see [`docs/RELEASE-SIGNING.md`](docs/RELEASE-SIGNING.md)).

## Install the Terminal Client (`cli/`)

Download the archive for your operating system from [Done When downloads](https://done-when.custd.dev/downloads). The
release includes Linux and macOS builds for x86-64 and ARM64, and a Windows x86-64 build. Compare the archive's SHA-256
with the digest in the [download manifest](https://done-when.custd.dev/downloads/manifest.json), extract it, and put
`done-when` or `done-when.exe` on your PATH. Run `done-when --version` to confirm the installation.

To run Rust checks locally:

```sh
cargo fmt --check
cargo clippy --workspace --all-targets -- -D warnings
cargo test --workspace
```

### Sign in

If your hosted app offers sign-in, run `done-when --host https://your-app.example login`
and open the URL it prints in a browser on the same machine. The app's OAuth client must
allow `http://localhost:43159/callback`. Done When's public site currently supports saved
items and owner links without an account.

### Work with a counter

```sh
done-when new counter --name "Pages" --target 100
done-when add "Pages" 25 --json
done-when show "Pages" --json
done-when tui
done-when watch "Pages"
```

The CLI remembers counters created on this device. Use `--json` for scripts and check the exit code before reading the
result. In `watch`, press `r` to refresh, `p` to pause or resume, and `q` to quit.

To retry a measurement, send the same key, timestamp and value. For a counter created on
the web, pass its owner link on standard input so it stays out of process arguments. Keep
the input file readable only by the account running the script.

```sh
done-when add - 25 --at 2026-11-19T09:00:00Z --idempotency-key source-reading-42 --json < owner-link.txt
```

CSV imports report each row and exit unsuccessfully if any row fails.

### Run meetings offline

Meeting commands save on this device first and then send. When the server cannot be reached, a save still exits 0 and
says `Saved on this device only: N change(s) wait to be sent`.

```sh
done-when meeting sync                 # send what waits and fetch the library
done-when meeting outbox list          # changes the server refused
done-when meeting outbox retry <id>
done-when meeting outbox discard <id>  # drop the change and take the server's copy
done-when meeting outbox adopt         # send work from before you signed in, as you
```

| Result | Exit code |
| --- | --- |
| Saved, or saved on this device only because the server cannot be reached | 0 |
| `meeting sync` while changes still wait or were refused | 1 |
| The server refused the change, or refused your sign-in | 1 |

Changes made while signed out, or by a version that did not separate accounts, are never sent by themselves, because
they may belong to someone else. Meeting commands say how many there are; `meeting outbox adopt` moves all of them into
the account you are signed in with and sends them. The desktop app shows the same work beside "Sign out" and asks before
it moves it. The two apps keep separate copies, so each offers only its own.

### Run or inspect a model

Open an existing model in Done When. Run it from a saved item name or pass its owner link
on standard input. A share link can read the latest saved results.

```sh
done-when model run - --seed 7 < owner-link.txt
done-when model show - --json < share-link.txt
```

The terminal browser shows histograms for saved models. The MCP server exposes
`run_model` for owners and `read_model_run` for owners and viewers.

### Write a project estimate

Open the project in Done When to get its owner link. Send the link on standard input
and give the earliest and latest delivery dates. `--at` records when the estimate was
made. Estimate submissions lack replay protection.

```sh
done-when remember < owner-link.txt
done-when tui
done-when estimate - --low 2026-12-10 --high 2026-12-20 --at 2026-11-19 --json < owner-link.txt
```

Share links give viewers read-only access. Keep owner links and sign-in credentials private.

## Deployment (`scripts/deploy.sh`)

Production runs two Custd Hosting apps bound to `haakco/done-when-app` (`main`):

- **`done-when-ssr`** (Node 26) — serves all web pages, SSR routes, and `/assets/*`
- **`done-when`** (Go 1.27) — serves `/api/v1/*` and proxies all non-API routes to `done-when-ssr`

Pushing to `main` automatically queues push deploys for **both** apps via Custd's GitHub webhook (`app-delivery`), in arbitrary order. The webhook does not wait for CI, so merge only when the pull request's `gate` check is green. `gate` passes when every CI job that the change needs passed.

Use `scripts/deploy.sh` as the deterministic ordered deploy and convergence verifier. It refuses to run on a dirty working tree or when `HEAD` does not match `origin/main`, deploys `done-when-ssr` first and waits until `state == "ready"`, `running == true`, and `sourceCommitSha == origin/main`, then deploys `done-when` and verifies the same convergence (exiting non-zero on `failed` or timeout), and prints both live apps' verified `appliedRevision` and `sourceCommitSha`:

```sh
./scripts/deploy.sh --dry-run
./scripts/deploy.sh --profile <custdctl-profile>
```

Options:
- `--dry-run` — print the exact commands without deploying
- `--profile <name>` — `custdctl` profile override (or set `CUSTD_PROFILE`)
- `--custdctl <path>` — path to `custdctl` binary (default: `custdctl` on `PATH`)
- `--ssr-app`, `--app`, `--company`, `--environment` — override `done-when-ssr` / `done-when` / `done-when` / `prod`
- `--wait-seconds <n>` — max seconds to wait per app for convergence (default: `300`)

### Verify hosted sign-in after deployment

Run `node scripts/check-hosted-sign-in.ts`. The check compares the app's exact issuer
and OAuth endpoints with its provider's live metadata. Then complete sign-in from
**My items** using an invited account and confirm the item list loads.
