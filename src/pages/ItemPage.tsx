import { APP_ITEM_ERROR_CODES, APP_ITEM_KINDS, APP_LINK_ROLES, AppItemError, type AppItemRead } from "@haakco/custd-sdk/browser";
import { useCallback, useEffect, useMemo, useState, useSyncExternalStore } from "react";
import { useLocation, useNavigate, useParams } from "react-router";
import { ItemFailed, Loading } from "../components/ItemStates";
import { WithData } from "../components/WithData";
import type { DoneWhenData, ItemAccess } from "../data";
import { useItemRead } from "../data/live";
import { itemKindOf, itemNameOf, KIND_PATH } from "../data/mappers";
import { rememberRecent } from "../lib/device";
import { ownerAccessFromHash } from "../lib/links";
import { useTvMode } from "../lib/use-motion";
import { CounterView } from "./CounterView";
import { DashboardView } from "./DashboardView";
import { ModelEmbed, ModelView } from "./ModelView";
import { PlanView } from "./PlanView";
import { ProjectView } from "./ProjectView";
import type { ItemViewProps } from "./view-props";

/** `/c/<share token>`, `/p/…`, `/m/…`, `/d/…`: the read-only page. */
export function SharePage() {
  const { token = "" } = useParams();
  return <WithData>{({ data }) => <ItemPage data={data} access={token} route="share" />}</WithData>;
}

export function ModelEmbedPage() {
  const { token = "" } = useParams();
  return <WithData>{() => <ModelEmbedRead token={token} />}</WithData>;
}

function ModelEmbedRead({ token }: { token: string }) {
  const read = useItemRead(token);
  if (read.status === "loading") return <Loading what="model" />;
  if (read.status === "error") return <ItemFailed error={read.error} what="model" retry={read.refresh} />;
  if (read.data.item.kind !== APP_ITEM_KINDS.uncertaintyModel || read.data.item.role !== APP_LINK_ROLES.share) {
    return <ItemFailed error={new AppItemError(404, APP_ITEM_ERROR_CODES.notFound)} what="model" />;
  }
  return <ModelEmbed access={token} read={read.data} />;
}

const emptySubscribe = () => () => {};

/** `/edit/<kind>#<owner token>`: the token stays in the fragment, so no server or page view sees it. */
export function OwnerPage() {
  const { hash } = useLocation();
  const hydrated = useSyncExternalStore(emptySubscribe, () => true, () => false);
  // Wait until post-hydration before inspecting the URL fragment: SSR never receives `#hash`,
  // so rendering Not Found on the server would mismatch client hydration (React #418).
  if (!hydrated) return <Loading what="item" />;
  const access = ownerAccessFromHash(hash);
  if (access === null) return <ItemFailed error={new AppItemError(404, APP_ITEM_ERROR_CODES.notFound)} what="item" />;
  return <WithData>{({ data }) => <ItemPage data={data} access={access} route="owner" />}</WithData>;
}

/**
 * Preserves unsaved plan edits in PlanView across background refetches by latching the
 * editor's read snapshot while the owner has unsaved edits, releasing it on save or reload.
 */
export function GuardedPlanView(view: ItemViewProps) {
  const [dirtySnapshot, setDirtySnapshot] = useState<AppItemRead | null>(null);

  const effectiveRead = dirtySnapshot ?? view.read;
  const remoteChangedWhileDirty =
    dirtySnapshot !== null &&
    dirtySnapshot.plan?.revision !== view.read.plan?.revision;

  const markDirty = useCallback(() => {
    if (!view.showOwnerTools) return;
    setDirtySnapshot((current) => current ?? view.read);
  }, [view.read, view.showOwnerTools]);

  const guardedData = useMemo<DoneWhenData>(
    () => ({
      ...view.data,
      async updatePlan(access, update) {
        const updated = await view.data.updatePlan(access, update);
        setDirtySnapshot(null);
        return updated;
      },
    }),
    [view.data],
  );

  return (
    <div
      onInputCapture={(event) => {
        if (event.target instanceof HTMLElement && event.target.closest("form")) {
          markDirty();
        }
      }}
      onChangeCapture={(event) => {
        if (event.target instanceof HTMLElement && event.target.closest("form")) {
          markDirty();
        }
      }}
    >
      {remoteChangedWhileDirty ? (
        <div className="notice notice--warn" role="status">
          <p>This plan changed elsewhere while you were editing. Your unsaved changes are kept below.</p>
          <button
            type="button"
            className="button"
            onClick={() => {
              setDirtySnapshot(null);
            }}
          >
            Load latest
          </button>
        </div>
      ) : null}
      <PlanView {...view} data={guardedData} read={effectiveRead} />
    </div>
  );
}

type ItemPageProps = { data: DoneWhenData; access: ItemAccess; route: "owner" | "share" };

/** Reads the item and shows the page for its kind. The URL's kind segment is only a hint. */
function ItemPage({ data, access, route }: ItemPageProps) {
  const read = useItemRead(access);
  const navigate = useNavigate();
  const { kind: kindSegment } = useParams();
  const location = useLocation();
  const tv = useTvMode();
  const kind = read.status === "ready" ? itemKindOf(read.data) : null;
  const role = read.status === "ready" ? read.data.item.role : null;
  useEffect(() => {
    if (kind === null) return;
    const segment = KIND_PATH[kind];
    // An owner token pasted into a share path moves into the fragment at once.
    if (route === "share" && role === APP_LINK_ROLES.owner && typeof access === "string") {
      void navigate(`/edit/${segment}${location.search}#${access}`, { replace: true });
    } else if (route === "share" && typeof access === "string" && !location.pathname.startsWith(`/${segment}/`)) {
      void navigate(`/${segment}/${access}${location.search}`, { replace: true });
    } else if (route === "owner" && kindSegment !== segment) {
      void navigate(`/edit/${segment}${location.search}${location.hash}`, { replace: true, state: location.state as unknown });
    }
  }, [kind, role, route, access, kindSegment, location, navigate]);

  const name = read.status === "ready" ? itemNameOf(read.data) : null;
  const itemUuid = read.status === "ready" ? read.data.item.itemUuid : null;
  useEffect(() => {
    if (kind === null || role === null || name === null || itemUuid === null) return;
    const segment = KIND_PATH[kind];
    const fragment = typeof access === "string" ? access : `item=${access.item}`;
    const path = role === APP_LINK_ROLES.owner ? `/edit/${segment}#${fragment}` : `/${segment}/${typeof access === "string" ? access : ""}`;
    rememberRecent({ itemUuid, kind, name, role, path, openedAt: new Date().toISOString() });
  }, [kind, role, name, itemUuid, access]);

  if (read.status === "loading") return <Loading what="item" />;
  if (read.status === "error") return <ItemFailed error={read.error} what="item" retry={read.refresh} />;
  // Big-screen mode shows the item as any viewer sees it, with no owner tools.
  const view = { data, access, read: read.data, live: read, showOwnerTools: !tv && route === "owner" && role === APP_LINK_ROLES.owner, ownerRoute: !tv && route === "owner", tv };
  if (kind === "plan") return <GuardedPlanView {...view} />;
  if (kind === "dashboard") return <DashboardView {...view} />;
  if (kind === "project") return <ProjectView {...view} />;
  if (kind === "model") return <ModelView {...view} />;
  if (kind === "meeting") {
    return <ItemFailed error={new AppItemError(404, APP_ITEM_ERROR_CODES.notFound)} what="meeting" />;
  }
  return <CounterView {...view} />;
}
