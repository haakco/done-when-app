#!/usr/bin/env bash
# Deterministic ordered deploy and convergence verifier for Done When on Custd Hosting.
#
# Pushing to `main` automatically queues push deploys for both Hosting apps via GitHub
# webhook in no fixed order. This script deploys `done-when-ssr` first, waits until it is
# ready and running on `origin/main`, then deploys `done-when` and verifies both live apps.
set -euo pipefail

SSR_APP="${DONE_WHEN_SSR_APP:-done-when-ssr}"
API_APP="${DONE_WHEN_APP:-done-when}"
COMPANY="${DONE_WHEN_COMPANY:-done-when}"
ENVIRONMENT="${DONE_WHEN_ENVIRONMENT:-prod}"
PROFILE="${CUSTD_PROFILE:-}"
CUSTDCTL="${CUSTDCTL:-custdctl}"
DRY_RUN=false
WAIT_SECONDS="${DONE_WHEN_WAIT_SECONDS:-300}"
POLL_INTERVAL="${DONE_WHEN_POLL_INTERVAL:-5}"

usage() {
  cat <<'EOF'
Usage: scripts/deploy.sh [options]

Verifies the local Git checkout is clean and matches origin/main, deploys both Custd
Hosting apps in safe order (done-when-ssr first, then done-when), waits for each app
to converge on origin/main, and prints both verified live versions.

Options:
  --dry-run             Print the exact commands without deploying
  --profile <name>      custdctl operator profile (or set CUSTD_PROFILE)
  --custdctl <path>     Path to custdctl binary (default: custdctl on PATH)
  --ssr-app <slug>      Custd SSR app slug (default: done-when-ssr)
  --app <slug>          Custd Go API app slug (default: done-when)
  --company <slug>      Custd company slug (default: done-when)
  --environment <slug>  Custd environment slug (default: prod)
  --wait-seconds <n>    Max seconds to wait per app for convergence (default: 300)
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
    --ssr-app)
      if [[ $# -lt 2 ]]; then
        echo "error: --ssr-app requires a value" >&2
        exit 2
      fi
      SSR_APP="$2"
      shift 2
      ;;
    --app)
      if [[ $# -lt 2 ]]; then
        echo "error: --app requires a value" >&2
        exit 2
      fi
      API_APP="$2"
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

if ! [[ "$WAIT_SECONDS" =~ ^[0-9]+$ ]] || (( WAIT_SECONDS <= 0 )); then
  echo "error: --wait-seconds must be a positive integer (got: $WAIT_SECONDS)" >&2
  exit 2
fi

if ! [[ "$POLL_INTERVAL" =~ ^[0-9]+$ ]] || (( POLL_INTERVAL <= 0 )); then
  echo "error: DONE_WHEN_POLL_INTERVAL must be a positive integer (got: $POLL_INTERVAL)" >&2
  exit 2
fi

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$REPO_ROOT"

if ! command -v git >/dev/null 2>&1; then
  echo "error: git not found on PATH." >&2
  exit 1
fi
if ! command -v node >/dev/null 2>&1; then
  echo "error: node not found on PATH." >&2
  exit 1
fi
if [[ "$DRY_RUN" != "true" ]] && ! command -v "$CUSTDCTL" >/dev/null 2>&1; then
  echo "error: custdctl not found ($CUSTDCTL). Pass --custdctl <path> or put custdctl on PATH." >&2
  exit 1
fi

COMMON_FLAGS=(--company "$COMPANY")
if [[ -n "$PROFILE" ]]; then
  COMMON_FLAGS+=(--profile "$PROFILE")
fi

run_cmd() {
  if [[ "$DRY_RUN" == "true" ]]; then
    printf '[dry-run]'
    printf ' %q' "$@"
    printf '\n'
    return 0
  fi
  "$@"
}

# Verify the checkout is clean and matches origin/main before deploying.
dirty_status="$(git status --porcelain)"
if [[ "$DRY_RUN" == "true" ]]; then
  HEAD_SHA="$(git rev-parse HEAD)"
  TARGET_SHA="$(git rev-parse origin/main 2>/dev/null || echo "$HEAD_SHA")"
  echo "[dry-run] verify clean working tree and HEAD == origin/main ($TARGET_SHA)"
  if [[ -n "$dirty_status" ]]; then
    echo "[dry-run] note: working tree is currently dirty; a real deploy would refuse."
  fi
  if [[ "$HEAD_SHA" != "$TARGET_SHA" ]]; then
    echo "[dry-run] note: HEAD ($HEAD_SHA) != origin/main ($TARGET_SHA); a real deploy would refuse."
  fi
else
  if [[ -n "$dirty_status" ]]; then
    echo "error: working tree is not clean; refusing to deploy an unchecked local tree." >&2
    echo "$dirty_status" >&2
    exit 1
  fi
  git fetch --quiet origin main
  HEAD_SHA="$(git rev-parse HEAD)"
  TARGET_SHA="$(git rev-parse origin/main)"
  if [[ "$HEAD_SHA" != "$TARGET_SHA" ]]; then
    echo "error: HEAD ($HEAD_SHA) does not match origin/main ($TARGET_SHA); refusing to deploy." >&2
    echo "Merge and push to origin/main, then check out origin/main before running scripts/deploy.sh." >&2
    exit 1
  fi
  echo "==> Verified clean working tree matching origin/main ($TARGET_SHA)"
fi

LAST_STATUS_JSON=""
RESUME_HINT="The two apps may be on different versions; run scripts/deploy.sh again to finish."

deploy_and_wait() {
  local label="$1"
  local app_slug="$2"
  local target_sha="$3"
  local app_flags=("${COMMON_FLAGS[@]}" --app "$app_slug" --environment "$ENVIRONMENT")

  echo "==> ${label}: trigger Hosting deploy (${app_slug})"
  run_cmd "$CUSTDCTL" apps hosting deploy "${app_flags[@]}"

  if [[ "$DRY_RUN" == "true" ]]; then
    run_cmd "$CUSTDCTL" apps hosting status "${app_flags[@]}" --json
    echo "[dry-run] wait until state==\"ready\" && running==true && sourceCommitSha==${target_sha} (timeout ${WAIT_SECONDS}s)"
    return 0
  fi

  echo "==> ${label}: wait for ${app_slug} to reach state=ready running=true sourceCommitSha=${target_sha}"
  local deadline=$((SECONDS + WAIT_SECONDS))
  local status_json=""
  local parsed=""
  local verdict=""
  local summary=""

  while true; do
    if ! status_json="$("$CUSTDCTL" apps hosting status "${app_flags[@]}" --json)"; then
      if (( SECONDS >= deadline )); then
        echo "error: could not read ${app_slug} status for ${WAIT_SECONDS}s. ${RESUME_HINT}" >&2
        exit 1
      fi
      echo "    status check failed; trying again" >&2
      sleep "$POLL_INTERVAL"
      continue
    fi
    parsed="$(node -e '
      const d = JSON.parse(process.argv[1]);
      const targetSha = process.argv[2];
      const state = typeof d.state === "string" ? d.state : "";
      const running = d.running === true;
      const appliedRevision = d.appliedRevision ?? "-";
      const declaredRevision = d.declaredRevision ?? "-";
      const sourceCommitSha = typeof d.sourceCommitSha === "string" ? d.sourceCommitSha : "";

      let verdict = "pending";
      if (state === "failed") {
        verdict = "failed";
      } else if (state === "ready" && running && sourceCommitSha === targetSha) {
        verdict = "ready";
      }

      const summary = [
        "state=" + (state || "unknown"),
        "running=" + String(d.running),
        "appliedRevision=" + String(appliedRevision),
        "declaredRevision=" + String(declaredRevision),
        "sourceCommitSha=" + (sourceCommitSha || "-"),
      ].join(" ");
      process.stdout.write(verdict + "\t" + summary);
    ' "$status_json" "$target_sha")"

    verdict="${parsed%%$'\t'*}"
    summary="${parsed#*$'\t'}"

    case "$verdict" in
      ready)
        echo "    converged: ${summary}"
        LAST_STATUS_JSON="$status_json"
        return 0
        ;;
      failed)
        echo "error: ${app_slug} deployment entered failed state (${summary})" >&2
        echo "$status_json" >&2
        echo "$RESUME_HINT" >&2
        exit 1
        ;;
    esac

    if (( SECONDS >= deadline )); then
      echo "error: timed out after ${WAIT_SECONDS}s waiting for ${app_slug} to converge on ${target_sha} (${summary})" >&2
      echo "$status_json" >&2
      echo "$RESUME_HINT" >&2
      exit 1
    fi

    sleep "$POLL_INTERVAL"
  done
}

deploy_and_wait "Step 1/2 (SSR)" "$SSR_APP" "$TARGET_SHA"
SSR_STATUS_JSON="$LAST_STATUS_JSON"

deploy_and_wait "Step 2/2 (Go API)" "$API_APP" "$TARGET_SHA"
API_STATUS_JSON="$LAST_STATUS_JSON"

if [[ "$DRY_RUN" == "true" ]]; then
  echo "Dry run complete."
  exit 0
fi

echo ""
echo "=== Verified Live Done When Deployments (origin/main: ${TARGET_SHA}) ==="
node -e '
  const targetSha = process.argv[1];
  const entries = [
    { label: process.argv[2], status: JSON.parse(process.argv[3]) },
    { label: process.argv[4], status: JSON.parse(process.argv[5]) },
  ];

  let ok = true;
  for (const { label, status } of entries) {
    const state = status.state ?? "unknown";
    const running = status.running === true;
    const appliedRevision = status.appliedRevision ?? "-";
    const declaredRevision = status.declaredRevision ?? "-";
    const sourceCommitSha = typeof status.sourceCommitSha === "string" ? status.sourceCommitSha : "";

    console.log(
      label.padEnd(14) +
        ": state=" + String(state) +
        " running=" + String(running) +
        " appliedRevision=" + String(appliedRevision) +
        " declaredRevision=" + String(declaredRevision) +
        " sourceCommitSha=" + (sourceCommitSha || "-")
    );

    if (state !== "ready" || !running || sourceCommitSha !== targetSha) {
      console.error(
        "error: " + label + " live status does not match origin/main (" + targetSha + ")"
      );
      ok = false;
    }
  }

  if (!ok) {
    process.exit(1);
  }
' "$TARGET_SHA" "$SSR_APP" "$SSR_STATUS_JSON" "$API_APP" "$API_STATUS_JSON"
