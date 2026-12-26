import { createHash } from "node:crypto";
import { mkdtempSync, readdirSync, readFileSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import { gateFailures, needsDesktopChecks, type NeededJobs } from "../scripts/ci-checks";
import {
  keepDesktopInstallers,
  packageVersion,
  parseReleaseTag,
  requireGreenGate,
  signingPlan,
  type CheckRun,
} from "../scripts/client-release";

const root = resolve(import.meta.dirname, "..");
const CUSTD = { CUSTD_DEPLOY_CLIENT_ID: "x", CUSTD_DEPLOY_CLIENT_SECRET: "x" };
const APPLE = { APPLE_CERTIFICATE: "x", APPLE_CERTIFICATE_PASSWORD: "x", APPLE_SIGNING_IDENTITY: "x" };
const NOTARY = { APPLE_API_KEY: "x", APPLE_API_ISSUER: "x", APPLE_API_KEY_ID: "x" };
const WINDOWS = { WINDOWS_CERTIFICATE: "x", WINDOWS_CERTIFICATE_PASSWORD: "x" };

describe("the CI gate", () => {
  const needs = (desktop: string, changed: string, changes = "success"): NeededJobs => ({
    changes: { result: changes, outputs: { desktop: changed } },
    web: { result: "success" },
    desktop: { result: desktop },
  });

  it("opens only when every job passed or the desktop job was not needed", () => {
    expect(gateFailures(needs("success", "true"))).toEqual([]);
    expect(gateFailures(needs("skipped", "false"))).toEqual([]);
    expect(gateFailures(needs("skipped", "true"))).toEqual(["desktop: skipped"]);
    expect(gateFailures(needs("failure", "true"))).toEqual(["desktop: failure"]);
    expect(gateFailures(needs("skipped", "", "failure"))).toEqual(["changes: failure", "desktop: skipped"]);
    expect(gateFailures({ ...needs("skipped", "false"), web: { result: "skipped" } })).toEqual(["web: skipped"]);
    expect(gateFailures({ ...needs("skipped", "false"), web: { result: "cancelled" } })).toEqual(["web: cancelled"]);
    expect(gateFailures({})).toEqual(["changes: missing"]);
  });

  it("needs every other job of the workflow", () => {
    const workflow = readFileSync(resolve(root, ".github/workflows/ci.yml"), "utf8");
    const jobs = [...workflow.slice(workflow.indexOf("\njobs:")).matchAll(/^ {2}([a-z0-9-]+):$/gm)].map((match) => match[1]);
    const needed = /^ {2}gate:\n[\s\S]*?needs: \[([^\]]+)\]/m.exec(workflow)?.[1]?.split(", ");
    expect(needed?.sort()).toEqual(jobs.filter((job) => job !== "gate").sort());
  });

  it("runs the desktop checks for files the desktop app is built from", () => {
    expect(needsDesktopChecks(["README.md", "client/src/api.rs"])).toBe(true);
    expect(needsDesktopChecks(["pnpm-lock.yaml"])).toBe(true);
    expect(needsDesktopChecks(["README.md", "server/go.mod", "src/pages/ApiPage.tsx"])).toBe(false);
  });
});

describe("a client release", () => {
  it("reads the version and scope from the tag", () => {
    expect(parseReleaseTag("cli-v0.4.0")).toEqual({ version: "0.4.0", scope: "cli" });
    expect(parseReleaseTag("v0.4.0-rc.1")).toEqual({ version: "0.4.0-rc.1", scope: "full" });
    expect(parseReleaseTag("client-v0.4.0")).toEqual({ version: "0.4.0", scope: "full" });
    expect(() => parseReleaseTag("cli-vnext")).toThrow(/cli-v<version>/);
  });

  it("reads the package version, not a dependency's", () => {
    expect(packageVersion('[package]\nname = "x"\nversion = "0.4.0"\n\n[dependencies]\ny = "1"\n')).toBe("0.4.0");
    expect(() => packageVersion('[package]\nname = "x"\n\n[dependencies.y]\nversion = "1.0.0"\n')).toThrow();
    expect(packageVersion(readFileSync(resolve(root, "cli/Cargo.toml"), "utf8"))).toMatch(/^\d+\.\d+\.\d+/);
  });

  it("lets the terminal client go out without desktop certificates, but never the installers", () => {
    expect(signingPlan("cli", CUSTD)).toEqual({ apple: false, windows: false });
    expect(signingPlan("cli", { ...CUSTD, ...APPLE })).toEqual({ apple: true, windows: false });
    expect(signingPlan("full", { ...CUSTD, ...APPLE, ...NOTARY, ...WINDOWS })).toEqual({ apple: true, windows: true });
    expect(() => signingPlan("full", { ...CUSTD, ...APPLE, ...NOTARY })).toThrow(/WINDOWS_CERTIFICATE/);
    expect(() => signingPlan("cli", {})).toThrow(/CUSTD_DEPLOY_CLIENT_ID/);
    expect(() => signingPlan("cli", { ...CUSTD, WINDOWS_CERTIFICATE: "x" })).toThrow(/WINDOWS_CERTIFICATE_PASSWORD/);
  });

  it("needs a green gate from GitHub Actions on the tagged commit", () => {
    const run = (conclusion: string | null, startedAt: string, slug = "github-actions"): CheckRun => ({
      status: conclusion === null ? "in_progress" : "completed",
      conclusion,
      started_at: startedAt,
      app: { slug },
    });
    expect(() => { requireGreenGate([run("failure", "2026-12-26T09:00:00Z"), run("success", "2026-12-26T10:00:00Z")]); }).not.toThrow();
    expect(() => { requireGreenGate([run("success", "2026-12-26T09:00:00Z"), run("failure", "2026-12-26T10:00:00Z")]); }).toThrow(/failure/);
    expect(() => { requireGreenGate([run(null, "2026-12-26T09:00:00Z")]); }).toThrow(/in_progress/);
    expect(() => { requireGreenGate([run("success", "2026-12-26T09:00:00Z", "someone-else")]); }).toThrow(/no "gate" check/);
    expect(() => { requireGreenGate([]); }).toThrow(/no "gate" check/);
  });
});

describe("the live desktop installers during a terminal-client release", () => {
  let dir: string;
  beforeEach(() => { dir = mkdtempSync(join(tmpdir(), "done-when-release-")); });
  afterEach(() => { rmSync(dir, { recursive: true, force: true }); });

  const body = "installer";
  const dmg = {
    os: "darwin", arch: "arm64", file: "Done When_0.3.0_aarch64.dmg",
    sha256: createHash("sha256").update(body).digest("hex"), size: body.length,
  };
  const cli = { os: "linux", arch: "x86_64", file: "done-when-v0.3.2-x86_64-unknown-linux-gnu.tar.gz", sha256: "0".repeat(64), size: 1 };
  const site = (artifacts: unknown[], file = new Response(body)) => {
    const asked: string[] = [];
    const fetchImpl = (url: string) => {
      asked.push(url);
      return Promise.resolve(url.endsWith("/manifest.json") ? Response.json({ version: "0.3.2", artifacts }) : file);
    };
    return { asked, fetchImpl: fetchImpl as typeof fetch };
  };

  it("are published again, and the old terminal clients are not", async () => {
    const { asked, fetchImpl } = site([cli, dmg]);
    expect(await keepDesktopInstallers(dir, fetchImpl)).toEqual(["darwin/arm64/Done When_0.3.0_aarch64.dmg"]);
    expect(readFileSync(join(dir, "darwin/arm64", dmg.file), "utf8")).toBe(body);
    expect(asked).toEqual([
      "https://done-when.custd.dev/downloads/manifest.json",
      "https://done-when.custd.dev/downloads/0.3.2/darwin/arm64/Done%20When_0.3.0_aarch64.dmg",
    ]);
  });

  it("stop the release when they cannot be read exactly", async () => {
    await expect(keepDesktopInstallers(dir, site([{ ...dmg, sha256: "0".repeat(64) }]).fetchImpl)).rejects.toThrow(/checksum/);
    await expect(keepDesktopInstallers(dir, site([dmg], new Response("", { status: 503 })).fetchImpl)).rejects.toThrow(/503/);
    await expect(keepDesktopInstallers(dir, site([{ ...dmg, file: "../x.dmg" }]).fetchImpl)).rejects.toThrow(/cannot read/);
    const down = () => Promise.resolve(new Response("", { status: 503 }));
    await expect(keepDesktopInstallers(dir, down as typeof fetch)).rejects.toThrow(/503/);
    expect(readdirSync(dir)).toEqual([]);
  });

  it("are none before the first release", async () => {
    const missing = () => Promise.resolve(new Response("", { status: 404 }));
    expect(await keepDesktopInstallers(dir, missing as typeof fetch)).toEqual([]);
  });
});
