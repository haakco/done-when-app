// The release decisions behind .github/workflows/client-release.yml.
//
//   node scripts/client-release.ts prepare            checks a release before anything is built
//   node scripts/client-release.ts keep-desktop <dir> adds the live desktop installers to a
//                                                     terminal-client-only release
//
// Custd serves one manifest, and a publish replaces all of it. A release without desktop
// installers must therefore publish the current ones again, or they would disappear.

import { execFileSync } from "node:child_process";
import { createHash } from "node:crypto";
import { appendFileSync, existsSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { resolve } from "node:path";
import process from "node:process";

const DOWNLOADS = "https://done-when.custd.dev/downloads";
const GATE_CHECK = "gate";
const SEMVER = /^\d+\.\d+\.\d+([-.+][0-9A-Za-z.-]+)?$/;

const PUBLISH_SECRETS = ["CUSTD_DEPLOY_CLIENT_ID", "CUSTD_DEPLOY_CLIENT_SECRET"];
const APPLE_SIGNING_SECRETS = ["APPLE_CERTIFICATE", "APPLE_CERTIFICATE_PASSWORD", "APPLE_SIGNING_IDENTITY"];
const APPLE_NOTARY_SECRETS = ["APPLE_API_KEY", "APPLE_API_ISSUER", "APPLE_API_KEY_ID"];
const WINDOWS_SIGNING_SECRETS = ["WINDOWS_CERTIFICATE", "WINDOWS_CERTIFICATE_PASSWORD"];

/** `cli` publishes the terminal client only; `full` also publishes signed desktop installers. */
export type ReleaseScope = "cli" | "full";
type Env = Record<string, string | undefined>;

export function parseReleaseTag(tag: string): { version: string; scope: ReleaseScope } {
  const match = /^(cli-v|client-v|v)(.+)$/.exec(tag);
  const version = match?.[2] ?? "";
  if (!SEMVER.test(version)) throw new Error(`tag "${tag}" is not cli-v<version>, client-v<version> or v<version>`);
  return { version, scope: match?.[1] === "cli-v" ? "cli" : "full" };
}

/** The version in the `[package]` part of a Cargo.toml. */
export function packageVersion(cargoToml: string): string {
  const section = /^\[package\]$([\s\S]*?)(?=^\[|(?![\s\S]))/m.exec(cargoToml)?.[1] ?? "";
  const version = /^version\s*=\s*"([^"]+)"/m.exec(section)?.[1];
  if (!version) throw new Error("cli/Cargo.toml has no package version");
  return version;
}

/** Which systems get signed terminal clients. A full release needs every secret; half a set is always a mistake. */
export function signingPlan(scope: ReleaseScope, env: Env): { apple: boolean; windows: boolean } {
  const absent = (names: string[]) => names.filter((name) => !env[name]);
  const required = scope === "full"
    ? [...PUBLISH_SECRETS, ...APPLE_SIGNING_SECRETS, ...APPLE_NOTARY_SECRETS, ...WINDOWS_SIGNING_SECRETS]
    : PUBLISH_SECRETS;
  const missing = new Set(absent(required));
  const complete = (names: string[]) => {
    const gaps = absent(names);
    if (gaps.length > 0 && gaps.length < names.length) gaps.forEach((name) => missing.add(name));
    return gaps.length === 0;
  };
  const plan = { apple: complete(APPLE_SIGNING_SECRETS), windows: complete(WINDOWS_SIGNING_SECRETS) };
  if (missing.size > 0) {
    throw new Error(`missing GitHub Actions secrets: ${[...missing].join(", ")}. See docs/RELEASE-SIGNING.md.`);
  }
  return plan;
}

export type CheckRun = {
  status: string;
  conclusion: string | null;
  started_at: string | null;
  app: { slug: string } | null;
};

/** Refuses a commit whose newest `gate` run from GitHub Actions is not green. */
export function requireGreenGate(runs: readonly CheckRun[]): void {
  const newest = runs
    .filter((run) => run.app?.slug === "github-actions")
    .sort((a, b) => (b.started_at ?? "").localeCompare(a.started_at ?? ""))[0];
  if (!newest) throw new Error(`the tagged commit has no "${GATE_CHECK}" check`);
  if (newest.status !== "completed" || newest.conclusion !== "success") {
    throw new Error(`the "${GATE_CHECK}" check of the tagged commit is ${newest.conclusion ?? newest.status}`);
  }
}

type Artifact = { os: string; arch: string; file: string; sha256: string; size: number };

function parseArtifact(value: unknown): Artifact {
  const { os, arch, file, sha256, size } = value as Partial<Record<keyof Artifact, unknown>>;
  const platform = /^[a-z0-9][a-z0-9_-]{0,31}$/;
  if (
    typeof os !== "string" || !platform.test(os) ||
    typeof arch !== "string" || !platform.test(arch) ||
    typeof file !== "string" || !/^[^/\\\p{Cc}]{1,128}$/u.test(file) || file === "." || file === ".." ||
    typeof sha256 !== "string" || !/^[0-9a-f]{64}$/.test(sha256) ||
    typeof size !== "number"
  ) {
    throw new Error("the live download manifest has an entry this release cannot read");
  }
  return { os, arch, file, sha256, size };
}

/**
 * Downloads every live file that is not a terminal client into `<dir>/<os>/<arch>/<file>` and checks
 * it against the manifest. Anything unexpected stops the release, because going on would remove a
 * download that people use. Returns the files it added.
 */
export async function keepDesktopInstallers(dir: string, fetchImpl: typeof fetch = fetch): Promise<string[]> {
  const response = await fetchImpl(`${DOWNLOADS}/manifest.json`, { signal: AbortSignal.timeout(30_000) });
  if (response.status === 404) return [];
  if (!response.ok) throw new Error(`the live download manifest answered HTTP ${response.status}`);
  const manifest = (await response.json()) as { version?: unknown; artifacts?: unknown };
  if (typeof manifest.version !== "string" || !SEMVER.test(manifest.version) || !Array.isArray(manifest.artifacts)) {
    throw new Error("the live download manifest is not in the expected form");
  }
  const cliPrefix = `done-when-v${manifest.version}-`;
  const kept: string[] = [];
  for (const artifact of manifest.artifacts.map(parseArtifact)) {
    if (artifact.file.startsWith(cliPrefix)) continue;
    const path = [artifact.os, artifact.arch, artifact.file];
    const url = [DOWNLOADS, ...[manifest.version, ...path].map(encodeURIComponent)].join("/");
    const download = await fetchImpl(url, { signal: AbortSignal.timeout(300_000) });
    if (!download.ok) throw new Error(`${artifact.file} answered HTTP ${download.status}`);
    const bytes = new Uint8Array(await download.arrayBuffer());
    if (bytes.length !== artifact.size || createHash("sha256").update(bytes).digest("hex") !== artifact.sha256) {
      throw new Error(`${artifact.file} does not match its published checksum`);
    }
    const target = resolve(dir, ...path);
    if (existsSync(target)) throw new Error(`${path.join("/")} is already in this release`);
    mkdirSync(resolve(target, ".."), { recursive: true });
    writeFileSync(target, bytes);
    kept.push(path.join("/"));
  }
  return kept;
}

function requireOnMain(commit: string): void {
  try {
    execFileSync("git", ["merge-base", "--is-ancestor", commit, "origin/main"], { stdio: "pipe" });
  } catch (error) {
    throw new Error(`commit ${commit} is not on origin/main`, { cause: error });
  }
}

async function gateRuns(env: Env, commit: string): Promise<CheckRun[]> {
  const url = `${env["GITHUB_API_URL"] ?? ""}/repos/${env["GITHUB_REPOSITORY"] ?? ""}/commits/${commit}/check-runs?check_name=${GATE_CHECK}&per_page=100`;
  const response = await fetch(url, {
    headers: { Accept: "application/vnd.github+json", Authorization: `Bearer ${env["GITHUB_TOKEN"] ?? ""}` },
    signal: AbortSignal.timeout(30_000),
  });
  if (!response.ok) throw new Error(`GitHub answered HTTP ${response.status} for the checks of ${commit}`);
  return ((await response.json()) as { check_runs: CheckRun[] }).check_runs;
}

async function prepare(env: Env): Promise<void> {
  const outputs: Record<string, string> = {};
  if (env["GITHUB_EVENT_NAME"] === "push") {
    const { version, scope } = parseReleaseTag(env["GITHUB_REF_NAME"] ?? "");
    const built = packageVersion(readFileSync("cli/Cargo.toml", "utf8"));
    if (built !== version) throw new Error(`the tag says ${version}, but cli/Cargo.toml says ${built}`);
    const signing = signingPlan(scope, env);
    // The checked-out commit, because GITHUB_SHA names the tag object for an annotated tag.
    const commit = execFileSync("git", ["rev-parse", "HEAD^{commit}"], { encoding: "utf8" }).trim();
    requireOnMain(commit);
    requireGreenGate(await gateRuns(env, commit));
    Object.assign(outputs, {
      version, scope, publish: "true",
      sign_apple: String(signing.apple), sign_windows: String(signing.windows),
    });
  } else {
    const version = env["INPUT_VERSION"] ?? "";
    if (!SEMVER.test(version)) throw new Error(`version "${version}" is not semver, for example 0.4.0-rc.1`);
    Object.assign(outputs, { version, scope: "full", publish: "false", sign_apple: "false", sign_windows: "false" });
  }
  const text = Object.entries(outputs).map(([name, value]) => `${name}=${value}\n`).join("");
  process.stdout.write(text);
  if (env["GITHUB_OUTPUT"]) appendFileSync(env["GITHUB_OUTPUT"], text);
}

async function main([command, dir]: string[]): Promise<void> {
  if (command === "prepare") {
    await prepare(process.env);
  } else if (command === "keep-desktop" && dir) {
    const kept = await keepDesktopInstallers(dir);
    console.log(kept.length > 0 ? `Kept live files:\n${kept.join("\n")}` : "No desktop installers are live.");
  } else {
    throw new Error("usage: client-release.ts prepare | keep-desktop <dir>");
  }
}

if (import.meta.main) {
  try {
    await main(process.argv.slice(2));
  } catch (error) {
    console.error(`Refusing to release: ${error instanceof Error ? error.message : String(error)}`);
    process.exitCode = 1;
  }
}
