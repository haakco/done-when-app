#!/usr/bin/env bash
# Releases both the Done When Go backend server (Custd Hosting) and the web app
# (static + prerendered dist) in one pass, then reads back and prints both live versions.
set -euo pipefail

APP="${DONE_WHEN_APP:-done-when}"
COMPANY="${DONE_WHEN_COMPANY:-done-when}"
ENVIRONMENT="${DONE_WHEN_ENVIRONMENT:-prod}"
PROFILE="${CUSTD_PROFILE:-}"
CUSTDCTL="${CUSTDCTL:-custdctl}"
DRY_RUN=false
WAIT_SECONDS="${DONE_WHEN_WAIT_SECONDS:-180}"
POLL_INTERVAL="${DONE_WHEN_POLL_INTERVAL:-5}"

usage() {
  cat <<'EOF'
Usage: scripts/deploy.sh [options]

Builds and deploys both the Done When Go server (Custd Hosting) and the web app
(./dist), then waits for and prints both live versions.

Options:
  --dry-run             Print the exact commands without building or deploying
  --profile <name>      custdctl operator profile (or set CUSTD_PROFILE)
  --custdctl <path>     Path to custdctl binary (default: custdctl on PATH)
  --app <slug>          Custd app slug (default: done-when)
  --company <slug>      Custd company slug (default: done-when)
  --environment <slug>  Custd environment slug (default: prod)
  --wait-seconds <n>    Max seconds to wait for live hosting status (default: 180)
  -h, --help            Show this help message
EOF
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --dry-run)
      DRY_RUN=true
      shift
      ;;
    --profile)
      if [[ $# -lt 2 ]]; then
        echo "error: --profile requires a value" >&2
        exit 2
      fi
      PROFILE="$2"
      shift 2
      ;;
    --custdctl)
      if [[ $# -lt 2 ]]; then
        echo "error: --custdctl requires a value" >&2
        exit 2
      fi
      CUSTDCTL="$2"
      shift 2
      ;;
    --app)
      if [[ $# -lt 2 ]]; then
        echo "error: --app requires a value" >&2
        exit 2
      fi
      APP="$2"
      shift 2
      ;;
    --company)
      if [[ $# -lt 2 ]]; then
        echo "error: --company requires a value" >&2
        exit 2
      fi
      COMPANY="$2"
      shift 2
      ;;
    --environment)
      if [[ $# -lt 2 ]]; then
        echo "error: --environment requires a value" >&2
        exit 2
      fi
      ENVIRONMENT="$2"
      shift 2
      ;;
    --wait-seconds)
      if [[ $# -lt 2 ]]; then
        echo "error: --wait-seconds requires a value" >&2
        exit 2
      fi
      WAIT_SECONDS="$2"
      shift 2
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    *)
      echo "error: unknown option: $1" >&2
      usage >&2
      exit 2
      ;;
  esac
done

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$REPO_ROOT"

COMMON_FLAGS=(--company "$COMPANY")
if [[ -n "$PROFILE" ]]; then
  COMMON_FLAGS+=(--profile "$PROFILE")
fi

HOSTING_FLAGS=("${COMMON_FLAGS[@]}" --app "$APP" --environment "$ENVIRONMENT")

run_cmd() {
  if [[ "$DRY_RUN" == "true" ]]; then
    printf '[dry-run]'
    printf ' %q' "$@"
    printf '\n'
    return 0
  fi
  "$@"
}

if [[ "$DRY_RUN" != "true" ]]; then
  if ! command -v "$CUSTDCTL" >/dev/null 2>&1; then
    echo "error: custdctl not found ($CUSTDCTL). Pass --custdctl <path> or put custdctl on PATH." >&2
    exit 1
  fi
  if ! command -v pnpm >/dev/null 2>&1; then
    echo "error: pnpm not found on PATH." >&2
    exit 1
  fi
fi

echo "==> Step 1/4: Deploy Go server (Custd Hosting)"
run_cmd "$CUSTDCTL" apps hosting deploy "${HOSTING_FLAGS[@]}"

echo "==> Step 2/4: Build and deploy web app (./dist)"
run_cmd pnpm build
run_cmd "$CUSTDCTL" apps deploy ./dist "${HOSTING_FLAGS[@]}"

if [[ "$DRY_RUN" == "true" ]]; then
  echo "==> Step 3/4: Read back live Go server status"
  run_cmd "$CUSTDCTL" apps hosting status "${HOSTING_FLAGS[@]}" --json
  echo "==> Step 4/4: Read back live web app status"
  run_cmd "$CUSTDCTL" apps show "${COMMON_FLAGS[@]}" "$APP" --json
  echo "Dry run complete."
  exit 0
fi

echo "==> Step 3/4: Wait for Go server live status"
deadline=$((SECONDS + WAIT_SECONDS))
hosting_json=""
while true; do
  hosting_json="$("$CUSTDCTL" apps hosting status "${HOSTING_FLAGS[@]}" --json)"
  state="$(node -e '
    const d = JSON.parse(process.argv[1]);
    const s = String(d.state ?? d.status ?? d.hosting?.state ?? "").toLowerCase();
    process.stdout.write(s);
  ' "$hosting_json" 2>/dev/null || true)"
  case "$state" in
    running|ready|healthy|live|active|deployed)
      break
      ;;
    failed|error|crashed)
      echo "error: Go server deployment entered failed state: $state" >&2
      echo "$hosting_json" >&2
      exit 1
      ;;
  esac
  if (( SECONDS >= deadline )); then
    echo "warning: timed out after ${WAIT_SECONDS}s waiting for hosting ready state (last state: ${state:-unknown})" >&2
    break
  fi
  sleep "$POLL_INTERVAL"
done

echo "==> Step 4/4: Read back live web app release"
app_json="$("$CUSTDCTL" apps show "${COMMON_FLAGS[@]}" "$APP" --json)"

echo ""
echo "=== Live Done When Deployment Versions ==="
node -e '
  const hosting = JSON.parse(process.argv[1]);
  const app = JSON.parse(process.argv[2]);

  const serverState = hosting.state ?? hosting.status ?? hosting.hosting?.state ?? "unknown";
  const serverRevision =
    hosting.activeRevision ??
    hosting.currentRevision ??
    hosting.revision ??
    hosting.latestRevision?.id ??
    hosting.revisions?.[0]?.id ??
    "-";
  const serverCommit =
    hosting.commitSha ??
    hosting.latestRevision?.commitSha ??
    hosting.revisions?.[0]?.commitSha ??
    "";

  const appObj = app.app ?? app;
  const webRelease = appObj.activeReleaseId ?? app.latestRelease?.releaseId ?? "-";
  const webStatus = appObj.status ?? "unknown";
  const webUrl = appObj.url ?? "-";

  console.log(`Go server : state=${serverState} revision=${serverRevision}${serverCommit ? ` commit=${serverCommit}` : ""}`);
  console.log(`Web app   : status=${webStatus} release=${webRelease} url=${webUrl}`);
' "$hosting_json" "$app_json"
