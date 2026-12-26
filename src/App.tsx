import { lazy, Suspense, useEffect } from "react";
import { NewPlanPage } from "./pages/NewPlanPage";
import { Navigate, Outlet, Route, Routes, useLocation } from "react-router";
import { isTauriDesktop } from "./components/desktop/desktop-bridge";
import { ErrorBoundary } from "./components/ErrorBoundary";
import { MeetingOutboxSync } from "./components/hud/MeetingOutboxSync";
import { Layout } from "./components/Layout";
import { DEFAULT_DESCRIPTION, DEFAULT_TITLE, publicRouteFor } from "./public-routes";
import { reloadOnMissingChunk } from "./lib/reload-on-missing-chunk";
import { ApiPage } from "./pages/ApiPage";
import { AuthCallbackPage } from "./pages/AuthCallbackPage";
import { HomePage } from "./pages/HomePage";
import { ModelEmbedPage, OwnerPage, SharePage } from "./pages/ItemPage";
import { MyItemsPage } from "./pages/MyItemsPage";
import { NewCounterPage } from "./pages/NewCounterPage";
import { NewDashboardPage } from "./pages/NewDashboardPage";
import { NewModelPage } from "./pages/NewModelPage";
import { NewProjectPage } from "./pages/NewProjectPage";
import { NotFoundPage } from "./pages/NotFoundPage";

const PlanExample = lazy(() => import("./pages/PlanExample"));
const MeetingExample = lazy(() => import("./pages/MeetingExample"));
const ProjectExample = lazy(() => import("./pages/ProjectExample"));
const ModelExample = lazy(() => import("./pages/ModelExample"));
const DashboardExample = lazy(() => import("./pages/DashboardExample"));
const ForecastingGuide = lazy(() => import("./pages/ForecastingGuide").then(({ ForecastingGuide }) => ({ default: ForecastingGuide })));
const NewMeetingPage = lazy(() => import("./pages/NewMeetingPage"));
const MeetingLibraryPage = lazy(() => import("./pages/MeetingLibraryPage"));
const MeetingTypePage = lazy(() => import("./pages/MeetingTypePage"));
const MeetingSummaryPage = lazy(() => import("./pages/MeetingSummaryPage"));
const MeetingHudPage = lazy(() => import("./pages/MeetingHudPage"));
const MeetingShareHudPage = lazy(() => import("./pages/MeetingShareHudPage"));

function usePublicRouteMeta() {
  const { pathname } = useLocation();
  useEffect(() => {
    const route = publicRouteFor(pathname);
    document.title = route ? route.title : DEFAULT_TITLE;
    const description = document.querySelector<HTMLMetaElement>('meta[name="description"]');
    if (description) {
      description.content = route ? route.description : DEFAULT_DESCRIPTION;
    }
  }, [pathname]);
}

/** Every app route. Keep public/custd-app.json's SPA fallbacks and shareable routes in step. */
export function App() {
  usePublicRouteMeta();
  useEffect(() => reloadOnMissingChunk(window, () => { window.location.reload(); }), []);
  return (
    <ErrorBoundary>
    <MeetingOutboxSync />
    <Routes>
      <Route path="embed/model/:token" element={<ModelEmbedPage />} />
      <Route path="meet/run/:runId" element={<Suspense fallback={<p role="status">Loading HUD…</p>}><MeetingHudPage /></Suspense>} />
      <Route path="meet/share/:token" element={<Suspense fallback={<p role="status">Loading meeting…</p>}><MeetingShareHudPage /></Suspense>} />
      <Route element={<Layout />}>
        <Route
          index
          element={
            isTauriDesktop() ? <Navigate to="/meet" replace /> : <HomePage />
          }
        />
        <Route path="examples" element={<Suspense fallback={<p role="status">Loading example…</p>}>
          <Outlet />
        </Suspense>}>
          <Route path="plan" element={<PlanExample />} />
          <Route path="meeting" element={<MeetingExample />} />
          <Route path="dashboard" element={<DashboardExample />} />
          <Route path="project" element={<ProjectExample />} />
          <Route path="model" element={<ModelExample />} />
        </Route>
        <Route path="help/forecasting" element={<Suspense fallback={<p role="status">Loading guide…</p>}><ForecastingGuide /></Suspense>} />
        <Route path="new/counter" element={<NewCounterPage />} />
        <Route path="new/project" element={<NewProjectPage />} />
        <Route path="new/model" element={<NewModelPage />} />
        <Route path="new/meeting" element={<Suspense fallback={<p role="status">Loading meeting form…</p>}><NewMeetingPage /></Suspense>} />
        <Route path="new/plan" element={<NewPlanPage />} />
        <Route path="plan/:token" element={<SharePage />} />
        <Route path="new/dashboard" element={<NewDashboardPage />} />
        <Route path="c/:token" element={<SharePage />} />
        <Route path="p/:token" element={<SharePage />} />
        <Route path="m/:token" element={<SharePage />} />
        <Route path="meet" element={<Suspense fallback={<p role="status">Loading meetings…</p>}><MeetingLibraryPage /></Suspense>} />
        <Route path="meet/types/:typeId" element={<Suspense fallback={<p role="status">Loading meeting type…</p>}><MeetingTypePage /></Suspense>} />
        <Route path="meet/summary/:runId" element={<Suspense fallback={<p role="status">Loading summary…</p>}><MeetingSummaryPage /></Suspense>} />
        <Route path="d/:token" element={<SharePage />} />
        <Route path="edit/:kind" element={<OwnerPage />} />
        <Route path="mine" element={<MyItemsPage />} />
        <Route path="api" element={<ApiPage />} />
        <Route path="auth/callback" element={<AuthCallbackPage />} />
        <Route path="*" element={<NotFoundPage />} />
      </Route>
    </Routes>
    </ErrorBoundary>
  );
}
