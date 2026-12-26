import { useQueryClient } from "@tanstack/react-query";
import { useEffect, useMemo, useState, type ReactNode } from "react";
import { useSession } from "../Session";
import {
  MeetingApiError,
  MeetingHudApiClient,
  claimStoredOwnerTokenIfSignedIn,
  createBrowserMeetingClient,
  meetingQueryKeys,
} from "../../data/meeting-hud-api";

const CLAIM_RETRY_MS = 10_000;

const CHECKING_SIGN_IN = (
  <div className="meeting-paper">
    <p role="status" className="muted">
      Checking sign-in…
    </p>
  </div>
);

function SessionMeetingClientProvider({
  waiting,
  children,
}: {
  readonly waiting: ReactNode;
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
              accountKey: account.key,
              bearerTokenProvider: (opts) =>
                opts?.forceRefresh ? account.refreshAccessToken() : account.accessToken(),
            }
          : undefined,
      ),
    [account],
  );

  // Meetings made before signing in join the account first: until then the account cannot open them.
  const [claimCheckedFor, setClaimCheckedFor] = useState<MeetingHudApiClient | null>(null);
  useEffect(() => {
    if (session.loading || !account) return undefined;
    let active = true;
    let retry: ReturnType<typeof setTimeout> | undefined;
    const claim = async (): Promise<void> => {
      try {
        const claimed = await claimStoredOwnerTokenIfSignedIn(client);
        if (active && claimed) {
          void queryClient.invalidateQueries({ queryKey: meetingQueryKeys.library() });
          void queryClient.invalidateQueries({ queryKey: meetingQueryKeys.types() });
        }
      } catch (err) {
        if (active && err instanceof MeetingApiError && err.isTransient) {
          retry = setTimeout(() => void claim(), CLAIM_RETRY_MS);
        }
      }
      if (active) setClaimCheckedFor(client);
    };
    void claim();
    return () => {
      active = false;
      clearTimeout(retry);
    };
  }, [account, client, queryClient, session.loading]);

  // The server and the first browser render both show this line, so the page hydrates cleanly, and no
  // request or throwaway owner link is made before sign-in is known (F105).
  if (session.loading || (account && claimCheckedFor !== client)) return <>{waiting}</>;

  return <>{children(client)}</>;
}

/**
 * Provides a session-aware `MeetingHudApiClient` (with Bearer auth & anonymous owner-link claim),
 * or uses an explicitly supplied client directly (e.g., in tests).
 */
export function WithMeetingClient({
  client,
  waiting = CHECKING_SIGN_IN,
  children,
}: {
  readonly client?: MeetingHudApiClient | undefined;
  /** Shown until it is known who is signed in. */
  readonly waiting?: ReactNode;
  readonly children: (resolvedClient: MeetingHudApiClient) => ReactNode;
}) {
  if (client) return <>{children(client)}</>;
  return <SessionMeetingClientProvider waiting={waiting}>{children}</SessionMeetingClientProvider>;
}
