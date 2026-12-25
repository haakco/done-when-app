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
              bearerTokenProvider: () =>
                account.accessToken().catch(() => undefined),
            }
          : undefined,
      ),
    [account],
  );

  useEffect(() => {
    if (!session.signedIn || !account) return undefined;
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
  }, [account, client, queryClient, session.signedIn]);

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
