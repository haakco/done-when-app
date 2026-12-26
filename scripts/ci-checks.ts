// Decides which checks a change needs, and whether the needed ones passed.
//
//   node scripts/ci-checks.ts changes <base> <head>   writes `desktop=true|false` for the workflow
//   node scripts/ci-checks.ts gate                    reads the jobs' results from NEEDS

import { execFileSync } from "node:child_process";
import { appendFileSync } from "node:fs";
import process from "node:process";

const DESKTOP_PATHS = [
  /^apps\/desktop\//,
  /^core\//,
  /^client\//,
  /^src\/components\/(hud|desktop)\//,
  /^src\/main\.tsx$/,
  /^src\/lib\/app-host\.ts$/,
  /^Cargo\.(toml|lock)$/,
  /^(package\.json|pnpm-lock\.yaml)$/,
  /^scripts\/ci-checks\.ts$/,
  /^\.github\/workflows\/(ci|desktop)\.yml$/,
];

const DESKTOP_JOB = "desktop";
const CHANGES_JOB = "changes";

export type NeededJobs = Record<string, { result: string; outputs?: Record<string, string> }>;

export function needsDesktopChecks(files: readonly string[]): boolean {
  return files.some((file) => DESKTOP_PATHS.some((pattern) => pattern.test(file)));
}

/** The reasons the gate stays shut. Only the desktop job may be skipped, and only when no desktop file changed. */
export function gateFailures(needs: NeededJobs): string[] {
  const failures: string[] = [];
  if (!needs[CHANGES_JOB]) failures.push(`${CHANGES_JOB}: missing`);
  const desktopNotNeeded =
    needs[CHANGES_JOB]?.result === "success" && needs[CHANGES_JOB].outputs?.["desktop"] === "false";
  for (const [job, { result }] of Object.entries(needs)) {
    if (result === "success") continue;
    if (job === DESKTOP_JOB && result === "skipped" && desktopNotNeeded) continue;
    failures.push(`${job}: ${result}`);
  }
  return failures;
}

function changedFiles(base: string | undefined, head: string | undefined): string[] {
  if (!base || !head || /^0+$/.test(base)) {
    throw new Error(`cannot tell what changed: base "${base ?? ""}", head "${head ?? ""}"`);
  }
  // Both names of a renamed file count, so moving a file out of a folder still checks that folder.
  return execFileSync("git", ["diff", "--name-only", "--no-renames", `${base}...${head}`], { encoding: "utf8" })
    .split("\n")
    .filter(Boolean);
}

function main([command, base, head]: string[]): void {
  if (command === "changes") {
    const line = `desktop=${String(needsDesktopChecks(changedFiles(base, head)))}`;
    console.log(line);
    if (process.env["GITHUB_OUTPUT"]) appendFileSync(process.env["GITHUB_OUTPUT"], `${line}\n`);
    return;
  }
  if (command === "gate") {
    const failures = gateFailures(JSON.parse(process.env["NEEDS"] ?? "{}") as NeededJobs);
    if (failures.length > 0) throw new Error(`these checks did not pass:\n  ${failures.join("\n  ")}`);
    console.log("Every needed check passed.");
    return;
  }
  throw new Error("usage: ci-checks.ts changes <base> <head> | gate");
}

if (import.meta.main) {
  try {
    main(process.argv.slice(2));
  } catch (error) {
    console.error(`error: ${error instanceof Error ? error.message : String(error)}`);
    process.exitCode = 1;
  }
}
