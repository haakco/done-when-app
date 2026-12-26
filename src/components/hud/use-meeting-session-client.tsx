import { useMemo, type ReactNode } from "react";
import { useSession } from "../Session";
import {
  MeetingHudApiClient,
  createBrowserMeetingClient,
} from "../../data/meeting-hud-api";

function SessionMeetingClientProvider({
  children,
}: {
  readonly children: (client: MeetingHudApiClient) => ReactNode;
}) {
  const session = useSession();
  const account = session.account;

  const client = useMemo(
    () =>
      createBrowserMeetingClient(
        account
          ? {
              bearerTokenProvider: (opts) =>
                (opts?.forceRefresh
                  ? account.refreshAccessToken()
                  : account.accessToken()
                ).catch(() => undefined),
            }
          : undefined,
      ),
    [account],
  );

  // Wait for client-side sign-in initialization before firing authenticated requests or minting a throwaway owner link (F105).
  if (typeof window !== "undefined" && session.loading) {
    return (
      <div className="meeting-paper">
        <p role="status" className="muted">
          Checking sign-in…
        </p>
      </div>
    );
  }

  return <>{children(client)}</>;
}

/**
 * Provides a session-aware `MeetingHudApiClient`,
 * or uses an explicitly supplied client directly (e.g., in tests).
 */
export function WithMeetingClient({
  client,
  children,
}: {
  readonly client?: MeetingHudApiClient | undefined;
  readonly children: (resolvedClient: MeetingHudApiClient) => ReactNode;
}) {
  if (client) return <>{children(client)}</>;
  return <SessionMeetingClientProvider>{children}</SessionMeetingClientProvider>;
}
