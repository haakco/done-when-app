import { useQueryClient } from "@tanstack/react-query";
import { useEffect, useMemo, type ReactNode } from "react";
import { useSession } from "../Session";
import {
  MeetingHudApiClient,
  claimStoredOwnerTokenIfSignedIn,
  createBrowserMeetingClient,
  loadStoredOwnerToken,
  meetingQueryKeys,
} from "../../data/meeting-hud-api";

function SessionMeetingClientProvider({
  children,
}: {
  readonly children: (client: MeetingHudApiClient) => ReactNode;
}) {
  const session = useSession();
  const queryClient = useQueryClient();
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

  useEffect(() => {
    if (session.loading || !session.signedIn || !account) return undefined;
    if (!loadStoredOwnerToken()) return undefined;
    let active = true;
    void claimStoredOwnerTokenIfSignedIn(client)
      .then((claimed) => {
        if (!active || !claimed) return;
        void Promise.all([
          queryClient.invalidateQueries({ queryKey: meetingQueryKeys.library() }),
          queryClient.invalidateQueries({ queryKey: meetingQueryKeys.types() }),
        ]);
      })
      .catch(() => undefined);
    return () => {
      active = false;
    };
  }, [account, client, queryClient, session.loading, session.signedIn]);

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
 * Provides a session-aware `MeetingHudApiClient` (with Bearer auth & anonymous owner-link claim),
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
