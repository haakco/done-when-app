import { useId, useState } from "react";
import {
  createBrowserMeetingClient,
  discardRunOutbox,
  listParkedOps,
  listPendingOps,
} from "../../data/meeting-hud-api";
import { useConfirmFocus } from "../use-confirm-focus";
import type { DesktopBridge } from "./desktop-bridge";
import { desktopAccountKey, desktopSessionFor, useDesktopSessionState } from "./desktop-session";
import { countUnsentChanges, sendAllPending, syncDesktop } from "./desktop-sync";
import "./desktop.css";

function discardStoredChanges(): void {
  const runIds = new Set([
    ...listPendingOps().map((op) => op.runId),
    ...listParkedOps().map((entry) => entry.op.runId),
  ]);
  for (const runId of runIds) discardRunOutbox(runId);
}

/** Sign-in for the desktop app. Signing out never drops unsent work without asking. */
export function DesktopAccountControl({ bridge }: { readonly bridge: DesktopBridge }) {
  const session = desktopSessionFor(bridge);
  const { info, pending, failure } = useDesktopSessionState(session);
  const [unsent, setUnsent] = useState(0);
  const [busy, setBusy] = useState(false);
  const [problem, setProblem] = useState<string | null>(null);
  const headingId = useId();
  const asking = unsent > 0;
  const { safeRef, triggerRef } = useConfirmFocus(asking, () => {
    setUnsent(0);
  });

  async function run(task: () => Promise<void>): Promise<void> {
    setBusy(true);
    setProblem(null);
    try {
      await task();
    } catch (error) {
      setProblem(error instanceof Error ? error.message : "Could not sign out.");
    } finally {
      setBusy(false);
    }
  }

  async function signOutWhenSent(): Promise<void> {
    const count = await countUnsentChanges(bridge);
    setUnsent(count);
    if (count === 0) await session.signOut();
  }

  async function syncThenSignOut(): Promise<void> {
    if (!info) return;
    const client = createBrowserMeetingClient({
      accountKey: desktopAccountKey(info),
      bearerTokenProvider: () => Promise.resolve(undefined),
    });
    const result = await syncDesktop(bridge, () => sendAllPending(client));
    if (result.unsent > 0) setProblem(result.message);
    await signOutWhenSent();
  }

  async function discardAndSignOut(): Promise<void> {
    if (await session.signOutAndDiscard(discardStoredChanges)) setUnsent(0);
  }

  if (!info) {
    return failure ? <span role="alert">{failure}</span> : null;
  }
  const disabled = pending || busy;
  const changesText = `${unsent} ${unsent === 1 ? "change" : "changes"}`;
  return (
    <>
      <button
        ref={triggerRef}
        type="button"
        className="link-button"
        disabled={disabled || (!info.signedIn && !info.authAvailable)}
        onClick={() => {
          if (info.signedIn) void run(signOutWhenSent);
          else void session.signIn();
        }}
      >
        {info.signedIn ? "Sign out" : pending ? "Finish signing in in your browser…" : "Sign in"}
      </button>
      {failure ?? (asking ? null : problem) ? <span role="alert">{failure ?? problem}</span> : null}
      {asking ? (
        <div className="desktop-backdrop">
          <div
            role="alertdialog"
            aria-modal="true"
            aria-labelledby={headingId}
            className="desktop-modal"
          >
            <h2 id={headingId} className="desktop-panel-title">
              {changesText} not sent yet
            </h2>
            <p>
              {changesText} to your meetings on {info.host} {unsent === 1 ? "exists" : "exist"} only
              on this computer. Signing out now deletes {unsent === 1 ? "it" : "them"} for good.
            </p>
            {problem ? <p role="alert">{problem}</p> : null}
            <div className="desktop-btn-row">
              <button
                type="button"
                className="desktop-btn desktop-btn--primary"
                disabled={disabled}
                onClick={() => {
                  void run(syncThenSignOut);
                }}
              >
                {busy ? "Working…" : "Sync, then sign out"}
              </button>
              <button
                type="button"
                className="desktop-btn desktop-btn--danger"
                disabled={disabled}
                onClick={() => {
                  void run(discardAndSignOut);
                }}
              >
                Delete {changesText} and sign out
              </button>
              <button
                ref={safeRef}
                type="button"
                className="desktop-btn"
                onClick={() => {
                  setUnsent(0);
                }}
              >
                Cancel
              </button>
            </div>
          </div>
        </div>
      ) : null}
    </>
  );
}
