import { useEffect, useId, useState } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { useConfirmFocus } from "../use-confirm-focus";
import type { DesktopBridge, DesktopSessionInfo } from "./desktop-bridge";
import { changes, syncAccount } from "./desktop-sync";
import "./desktop.css";

/**
 * Says that this computer holds unsent changes without an account, and moves them into the
 * signed-in one when the person agrees. Someone else may have made them, so nothing moves unasked.
 */
export function StrandedWork({
  bridge,
  info,
}: {
  readonly bridge: DesktopBridge;
  readonly info: DesktopSessionInfo;
}) {
  const queryClient = useQueryClient();
  const [count, setCount] = useState(0);
  const [asking, setAsking] = useState(false);
  const [busy, setBusy] = useState(false);
  const [status, setStatus] = useState<{ text: string; failed: boolean } | null>(null);
  const headingId = useId();
  const { safeRef, triggerRef } = useConfirmFocus(asking, () => {
    if (!busy) setAsking(false);
  });

  useEffect(() => {
    let current = true;
    bridge.getUnassignedWork().then(
      (found) => {
        if (current) setCount(found.canAssign ? found.unsent : 0);
      },
      (error: unknown) => {
        if (current) setStatus({ text: messageOf(error), failed: true });
      },
    );
    return () => {
      current = false;
    };
  }, [bridge]);

  async function moveIn(): Promise<void> {
    setBusy(true);
    setStatus(null);
    try {
      await bridge.claimUnassignedWork();
      setCount(0);
      setAsking(false);
      const result = await syncAccount(bridge, info);
      setStatus({ text: result.message, failed: result.failed });
      await queryClient.invalidateQueries();
    } catch (error) {
      setStatus({ text: messageOf(error), failed: true });
    } finally {
      setBusy(false);
    }
  }

  const statusLine = status ? (
    <span role={status.failed ? "alert" : "status"}>{status.text}</span>
  ) : null;
  return (
    <>
      {asking ? null : statusLine}
      {count > 0 ? (
        <button
          ref={triggerRef}
          type="button"
          className="link-button"
          onClick={() => {
            setAsking(true);
          }}
        >
          {changes(count)} without an account
        </button>
      ) : null}
      {asking ? (
        <div className="desktop-backdrop">
          <div
            role="alertdialog"
            aria-modal="true"
            aria-labelledby={headingId}
            className="desktop-modal"
          >
            <h2 id={headingId} className="desktop-panel-title">
              Move {changes(count)} into your account?
            </h2>
            <p>
              This computer holds {changes(count)} to meetings that {count === 1 ? "was" : "were"}{" "}
              never sent: made while signed out, or by an older version of the app. If other people
              use this computer, they may not be yours.
            </p>
            <p>
              Moving them in sends them to {info.host} as you. You cannot undo that. Until then they
              stay on this computer.
            </p>
            {statusLine}
            <div className="desktop-btn-row">
              <button
                type="button"
                className="desktop-btn desktop-btn--primary"
                disabled={busy}
                onClick={() => {
                  void moveIn();
                }}
              >
                {busy ? "Moving…" : `Move ${changes(count)} into my account`}
              </button>
              <button
                ref={safeRef}
                type="button"
                className="desktop-btn"
                disabled={busy}
                onClick={() => {
                  setAsking(false);
                }}
              >
                Not now
              </button>
            </div>
          </div>
        </div>
      ) : null}
    </>
  );
}

function messageOf(error: unknown): string {
  return error instanceof Error ? error.message : "The desktop app did not answer.";
}
