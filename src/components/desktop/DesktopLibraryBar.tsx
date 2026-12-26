import { useCallback, useEffect, useState, type SubmitEvent } from "react";
import type { MeetingHudApiClient } from "../../data/meeting-hud-api";
import { setDesktopHost } from "../../lib/app-host";
import { ConfirmPanel } from "../ConfirmPanel";
import { DesktopActions } from "./DesktopActions";
import {
  isTauriDesktop,
  normalizeDesktopError,
  type DesktopBridge,
  type DesktopImportReport,
  type DesktopSessionInfo,
  type DesktopUnassignedWork,
} from "./desktop-bridge";
import { sendAllPending, syncDesktop } from "./desktop-sync";

const AUTH_BUTTON_ID = "desktop-auth-button";
const IMPORT_BUTTON_ID = "desktop-import-button";

function count(amount: number, noun: string): string {
  return `${amount} ${noun}${amount === 1 ? "" : "s"}`;
}

interface FinishedImport {
  readonly folderPath: string;
  readonly report: DesktopImportReport;
}

export interface DesktopLibraryBarProps {
  readonly bridge: DesktopBridge;
  readonly client: MeetingHudApiClient;
  readonly typeIds: readonly string[];
  readonly pendingCount: number;
  /** Reloads every meeting list after something here may have changed them. */
  readonly onLibraryChanged: () => Promise<void>;
}

/** Session, sync, import and action controls of the desktop app, above the meeting library. */
export function DesktopLibraryBar({
  bridge,
  client,
  typeIds,
  pendingCount,
  onLibraryChanged,
}: DesktopLibraryBarProps) {
  const [session, setSession] = useState<DesktopSessionInfo | null>(null);
  const [unassigned, setUnassigned] = useState<DesktopUnassignedWork | null>(null);
  const [isBusy, setIsBusy] = useState(false);
  const [status, setStatus] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [openForm, setOpenForm] = useState<"host" | "import" | null>(null);
  const [hostDraft, setHostDraft] = useState("");
  const [folderPath, setFolderPath] = useState("");
  const [unsentAtSignOut, setUnsentAtSignOut] = useState(0);
  const [lastImport, setLastImport] = useState<FinishedImport | null>(null);
  const [areActionsOpen, setAreActionsOpen] = useState(false);

  const showSession = useCallback((next: DesktopSessionInfo): void => {
    setSession(next);
    setHostDraft(next.host);
  }, []);

  useEffect(() => {
    let active = true;
    Promise.all([bridge.getDesktopSession(), bridge.getUnassignedWork()])
      .then(([nextSession, nextUnassigned]) => {
        if (!active) return;
        showSession(nextSession);
        setUnassigned(nextUnassigned);
      })
      .catch((err: unknown) => {
        if (active) setError(normalizeDesktopError(err).message);
      });
    return () => {
      active = false;
    };
  }, [bridge, showSession]);

  /** Runs one task at a time, shows how it ended and reloads what it may have changed. */
  async function run(task: () => Promise<string | null>): Promise<void> {
    if (isBusy) return;
    setIsBusy(true);
    setError(null);
    setStatus(null);
    try {
      setStatus(await task());
      setUnassigned(await bridge.getUnassignedWork());
      await onLibraryChanged();
    } catch (err) {
      setError(normalizeDesktopError(err).message);
    } finally {
      setIsBusy(false);
    }
  }

  async function signIn(): Promise<string | null> {
    showSession(await bridge.desktopSignIn());
    return null;
  }

  async function signOut(discardUnsent: boolean): Promise<string | null> {
    const result = await bridge.desktopSignOut(discardUnsent);
    if (result.status === "unsentWork") {
      setUnsentAtSignOut(result.count);
      return null;
    }
    setUnsentAtSignOut(0);
    showSession(result.session);
    return "Signed out.";
  }

  async function sync(): Promise<string | null> {
    if (!bridge.syncLocalNow) return null;
    const result = await syncDesktop(bridge, () => sendAllPending(client));
    if (result.failed) throw new Error(result.message);
    return result.message;
  }

  async function importFolder(path: string, force: boolean): Promise<string | null> {
    setLastImport(null);
    const report = await bridge.importMeetingHudFolder(path, force);
    setOpenForm(null);
    setLastImport({ folderPath: path, report });
    return `Imported ${count(report.typesImported, "type")} and ${count(report.runsImported, "run")}.`;
  }

  function handleSwitchHost(event: SubmitEvent<HTMLFormElement>): void {
    event.preventDefault();
    void run(async () => {
      if (!bridge.setDesktopHost) return null;
      const next = await bridge.setDesktopHost(hostDraft.trim());
      setDesktopHost(next.host);
      showSession(next);
      setOpenForm(null);
      if (isTauriDesktop()) window.location.reload();
      return `Switched host to ${next.host}.`;
    });
  }

  function handleImport(event: SubmitEvent<HTMLFormElement>): void {
    event.preventDefault();
    const path = folderPath.trim();
    if (!path) {
      setError("Enter a workspace folder path.");
      return;
    }
    void run(() => importFolder(path, false));
  }

  const conflicts = lastImport?.report.skippedConflicts ?? [];
  const failures = lastImport?.report.failures ?? [];
  const mustSignInAgain = Boolean(session?.signInProblem);

  return (
    <div className="desktop-library-bar" role="region" aria-label="Desktop session">
      <div className="desktop-library-meta">
        <span>{session ? session.host : "Connecting…"}</span>
        {session ? (
          <span
            className={
              session.signedIn && !mustSignInAgain
                ? "desktop-badge desktop-badge--allowed"
                : "desktop-badge desktop-badge--ask"
            }
          >
            {mustSignInAgain ? "Sign in again" : session.signedIn ? "Signed in" : "Signed out"}
          </span>
        ) : null}
        {pendingCount > 0 ? (
          <span className="desktop-badge desktop-badge--ask">{pendingCount} pending local</span>
        ) : null}
      </div>

      <div className="desktop-btn-row">
        {session && (!session.signedIn || mustSignInAgain) ? (
          <button
            type="button"
            className="desktop-btn desktop-btn--primary"
            disabled={isBusy || !session.authAvailable}
            onClick={() => {
              void run(signIn);
            }}
          >
            Sign in
          </button>
        ) : null}
        {session?.signedIn ? (
          <button
            id={AUTH_BUTTON_ID}
            type="button"
            className="desktop-btn"
            disabled={isBusy}
            onClick={() => {
              void run(() => signOut(false));
            }}
          >
            Sign out
          </button>
        ) : null}
        {bridge.syncLocalNow ? (
          <button
            type="button"
            className="desktop-btn"
            disabled={isBusy}
            onClick={() => {
              void run(sync);
            }}
          >
            Sync now
          </button>
        ) : null}
        <button
          id={IMPORT_BUTTON_ID}
          type="button"
          className="desktop-btn"
          onClick={() => {
            setOpenForm((prev) => (prev === "import" ? null : "import"));
          }}
        >
          Import workspace…
        </button>
        {bridge.setDesktopHost ? (
          <button
            type="button"
            className="desktop-btn"
            onClick={() => {
              setOpenForm((prev) => (prev === "host" ? null : "host"));
            }}
          >
            Switch host
          </button>
        ) : null}
        <button
          type="button"
          className="desktop-btn"
          onClick={() => {
            setAreActionsOpen(true);
          }}
        >
          Actions…
        </button>
      </div>

      {openForm === "host" ? (
        <form className="desktop-btn-row" onSubmit={handleSwitchHost}>
          <label htmlFor="desktop-host-input" className="visually-hidden">
            Server host URL
          </label>
          <input
            id="desktop-host-input"
            type="url"
            required
            className="desktop-input"
            placeholder="https://done-when.custd.dev"
            value={hostDraft}
            onChange={(e) => {
              setHostDraft(e.target.value);
            }}
          />
          <button type="submit" className="desktop-btn desktop-btn--primary" disabled={isBusy}>
            Save host
          </button>
          <button
            type="button"
            className="desktop-btn"
            onClick={() => {
              setOpenForm(null);
            }}
          >
            Cancel
          </button>
        </form>
      ) : null}

      {openForm === "import" ? (
        <form className="desktop-btn-row" onSubmit={handleImport}>
          <label htmlFor="desktop-workspace-input" className="visually-hidden">
            Workspace folder path
          </label>
          <input
            id="desktop-workspace-input"
            type="text"
            className="desktop-input"
            placeholder="/path/to/meeting-hud-folder"
            value={folderPath}
            onChange={(e) => {
              setFolderPath(e.target.value);
            }}
          />
          <button type="submit" className="desktop-btn desktop-btn--primary" disabled={isBusy}>
            Import folder
          </button>
          <button
            type="button"
            className="desktop-btn"
            onClick={() => {
              setOpenForm(null);
            }}
          >
            Cancel
          </button>
        </form>
      ) : null}

      {unassigned && unassigned.unsent > 0 ? (
        <div className="desktop-confirm-banner" role="status">
          <span>
            {count(unassigned.unsent, "change")} saved on this computer{" "}
            {unassigned.unsent === 1 ? "has" : "have"} no account and{" "}
            {unassigned.unsent === 1 ? "is" : "are"} not synced.
            {unassigned.canAssign ? " Add them only if they are yours." : " Sign in to add them."}
          </span>
          {unassigned.canAssign ? (
            <button
              type="button"
              className="desktop-btn desktop-btn--primary"
              disabled={isBusy}
              onClick={() => {
                void run(async () => {
                  await bridge.claimUnassignedWork();
                  return sync();
                });
              }}
            >
              They are mine, add them
            </button>
          ) : null}
        </div>
      ) : null}

      {unsentAtSignOut > 0 ? (
        <ConfirmPanel
          label="Sign out with unsent changes"
          className="desktop-confirm-banner"
          returnFocusId={AUTH_BUTTON_ID}
          onCancel={() => {
            setUnsentAtSignOut(0);
          }}
        >
          <span>
            {count(unsentAtSignOut, "change")} made here could not be sent. Signing out now deletes{" "}
            {unsentAtSignOut === 1 ? "it" : "them"} for good.
          </span>
          <div className="desktop-btn-row">
            <button
              type="button"
              className="desktop-btn desktop-btn--primary"
              onClick={() => {
                setUnsentAtSignOut(0);
              }}
            >
              Stay signed in
            </button>
            <button
              type="button"
              className="desktop-btn desktop-btn--danger"
              disabled={isBusy}
              onClick={() => {
                void run(() => signOut(true));
              }}
            >
              Delete and sign out
            </button>
          </div>
        </ConfirmPanel>
      ) : null}

      {lastImport && conflicts.length > 0 ? (
        <ConfirmPanel
          label="Import conflicts"
          className="desktop-confirm-banner"
          returnFocusId={IMPORT_BUTTON_ID}
          onCancel={() => {
            setLastImport(null);
          }}
        >
          <span>Changed online since the last import, so these were left alone:</span>
          <ul className="desktop-list">
            {conflicts.map((conflict) => (
              <li key={conflict.item}>
                {conflict.item}: {conflict.reason}
              </li>
            ))}
          </ul>
          <div className="desktop-btn-row">
            <button
              type="button"
              className="desktop-btn desktop-btn--primary"
              onClick={() => {
                setLastImport(null);
              }}
            >
              Keep the online versions
            </button>
            <button
              type="button"
              className="desktop-btn desktop-btn--danger"
              disabled={isBusy}
              onClick={() => {
                void run(() => importFolder(lastImport.folderPath, true));
              }}
            >
              Replace with the folder’s versions
            </button>
          </div>
        </ConfirmPanel>
      ) : null}

      {isBusy || status ? (
        <p className="desktop-muted" role="status">
          {isBusy ? "Working…" : status}
        </p>
      ) : null}
      {failures.length > 0 ? (
        <div className="desktop-library-error" role="alert">
          <p>These could not be imported:</p>
          <ul>
            {failures.map((failure) => (
              <li key={failure.item}>
                {failure.item}: {failure.error}
              </li>
            ))}
          </ul>
        </div>
      ) : null}
      {error ?? session?.signInProblem ? (
        <p className="desktop-library-error" role="alert">
          {error ?? session?.signInProblem}
        </p>
      ) : null}

      {areActionsOpen ? (
        <DesktopActions
          bridge={bridge}
          client={client}
          typeIds={typeIds}
          onClose={() => {
            setAreActionsOpen(false);
          }}
        />
      ) : null}
    </div>
  );
}
