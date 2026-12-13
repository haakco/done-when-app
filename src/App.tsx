import { lazy, Suspense, useEffect } from "react";
import { NewPlanPage } from "./pages/NewPlanPage";
import { Outlet, Route, Routes, useLocation } from "react-router";
import { Layout } from "./components/Layout";
import { DEFAULT_DESCRIPTION, DEFAULT_TITLE, publicRouteFor } from "./public-routes";
import { ApiPage } from "./pages/ApiPage";
import { AuthCallbackPage } from "./pages/AuthCallbackPage";
import { HomePage } from "./pages/HomePage";
import { ModelEmbedPage, OwnerPage, SharePage } from "./pages/ItemPage";
import { MyItemsPage } from "./pages/MyItemsPage";
import { NewCounterPage } from "./pages/NewCounterPage";
import { NewDashboardPage } from "./pages/NewDashboardPage";
import { NewMeetingPage } from "./pages/NewMeetingPage";
import { NewModelPage } from "./pages/NewModelPage";
import { NewProjectPage } from "./pages/NewProjectPage";
import { NotFoundPage } from "./pages/NotFoundPage";

const PlanExample = lazy(() => import("./pages/PlanExample"));
const MeetingExample = lazy(() => import("./pages/MeetingExample"));
const ProjectExample = lazy(() => import("./pages/ProjectExample"));
const ModelExample = lazy(() => import("./pages/ModelExample"));
const DashboardExample = lazy(() => import("./pages/DashboardExample"));
const ForecastingGuide = lazy(() => import("./pages/ForecastingGuide").then(({ ForecastingGuide }) => ({ default: ForecastingGuide })));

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
  return (
    <Routes>
      <Route path="embed/model/:token" element={<ModelEmbedPage />} />
      <Route element={<Layout />}>
        <Route index element={<HomePage />} />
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
        <Route path="new/meeting" element={<NewMeetingPage />} />
        <Route path="new/plan" element={<NewPlanPage />} />
        <Route path="plan/:token" element={<SharePage />} />
        <Route path="new/dashboard" element={<NewDashboardPage />} />
        <Route path="c/:token" element={<SharePage />} />
        <Route path="p/:token" element={<SharePage />} />
        <Route path="m/:token" element={<SharePage />} />
        <Route path="meet/:token" element={<SharePage />} />
        <Route path="d/:token" element={<SharePage />} />
        <Route path="edit/:kind" element={<OwnerPage />} />
        <Route path="mine" element={<MyItemsPage />} />
        <Route path="api" element={<ApiPage />} />
        <Route path="auth/callback" element={<AuthCallbackPage />} />
        <Route path="*" element={<NotFoundPage />} />
      </Route>
    </Routes>
  );
}
