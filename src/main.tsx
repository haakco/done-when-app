import type { AppWebSocket, AppWebSocketFactory } from "@haakco/custd-sdk";
import { CustdHostedAppProvider } from "@haakco/custd-react";
import { HydrationBoundary, QueryClient, QueryClientProvider, type DehydratedState } from "@tanstack/react-query";
import { StrictMode, type ReactNode } from "react";
import { createRoot, hydrateRoot } from "react-dom/client";
import { BrowserRouter, useNavigate } from "react-router";
import { App } from "./App";
import {
  createTauriFetch,
  isTauriDesktop,
} from "./components/desktop/desktop-bridge";
import "@haakco/custd-react/account-menu.css";
import "./components/desktop/desktop.css";
import "./styles/app.css";
import "./styles/meeting-paper.css";
import "./styles/hud.css";

const SSR_DATA_ELEMENT_ID = "__DONE_WHEN_SSR_DATA__";

const root = document.getElementById("root");
if (root === null) {
  throw new Error("The page is missing #root");
}

const queryClient = new QueryClient({
  defaultOptions: {
    queries: { refetchIntervalInBackground: false, retry: 1 },
    mutations: { retry: false },
  },
});

// One session per browser, not per tab: a member who signed in stays signed in when Done When opens in
// another tab or after the browser restarts. Sign-out clears it for every tab.
const desktopWebSocket: AppWebSocketFactory | null =
  typeof WebSocket === "function"
    ? (url: string): AppWebSocket => {
        const ws = new WebSocket(url);
        let onopen: AppWebSocket["onopen"] = null;
        let onmessage: AppWebSocket["onmessage"] = null;
        let onclose: AppWebSocket["onclose"] = null;
        let onerror: AppWebSocket["onerror"] = null;
        ws.onopen = (ev) => {
          onopen?.(ev);
        };
        ws.onmessage = (ev) => {
          onmessage?.({ data: ev.data });
        };
        ws.onclose = (ev) => {
          onclose?.({ code: ev.code });
        };
        ws.onerror = (ev) => {
          onerror?.(ev);
        };
        return {
          get readyState() {
            return ws.readyState;
          },
          get onopen() {
            return onopen;
          },
          set onopen(handler) {
            onopen = handler;
          },
          get onmessage() {
            return onmessage;
          },
          set onmessage(handler) {
            onmessage = handler;
          },
          get onclose() {
            return onclose;
          },
          set onclose(handler) {
            onclose = handler;
          },
          get onerror() {
            return onerror;
          },
          set onerror(handler) {
            onerror = handler;
          },
          send: (data: string) => {
            ws.send(data);
          },
          close: (code?: number, reason?: string) => {
            ws.close(code, reason);
          },
        };
      }
    : null;

const HOSTED_APP_OPTIONS = isTauriDesktop()
  ? {
      signInStorage: window.localStorage,
      fetch: createTauriFetch(),
      webSocket: desktopWebSocket,
    }
  : { signInStorage: window.localStorage };

/** Starts the hosted app once; a finished sign-in returns to the page it began on. */
function HostedApp({ children }: { children: ReactNode }) {
  const navigate = useNavigate();
  return (
    <CustdHostedAppProvider
      options={HOSTED_APP_OPTIONS}
      onSignInComplete={(returnTo) => {
        void navigate(returnTo, { replace: true });
      }}
    >
      {children}
    </CustdHostedAppProvider>
  );
}

function readDehydratedState(): DehydratedState | undefined {
  const el = document.getElementById(SSR_DATA_ELEMENT_ID);
  if (!el?.textContent) return undefined;
  try {
    return JSON.parse(el.textContent) as DehydratedState;
  } catch {
    return undefined;
  }
}

const dehydratedState = readDehydratedState();
const tree = (
  <StrictMode>
    <QueryClientProvider client={queryClient}>
      <HydrationBoundary state={dehydratedState}>
        <BrowserRouter>
          <HostedApp>
            <App />
          </HostedApp>
        </BrowserRouter>
      </HydrationBoundary>
    </QueryClientProvider>
  </StrictMode>
);

// Without data the server sent only a placeholder, which may differ from this browser's: nothing to hydrate.
if (dehydratedState?.queries.length && root.hasChildNodes()) {
  hydrateRoot(root, tree);
} else {
  createRoot(root).render(tree);
}
