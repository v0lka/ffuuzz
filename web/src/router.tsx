import { createBrowserRouter } from "react-router-dom";
import { lazy, Suspense } from "react";
import Layout from "@/components/Layout";
import { LoadingSpinner } from "@/components/LoadingSpinner";
import NotFoundPage from "@/pages/NotFoundPage";

// Every feature route loads independently of the navigation shell.
const DashboardPage = lazy(() => import("@/pages/DashboardPage"));
const RecordingsPage = lazy(() => import("@/pages/RecordingsPage"));
const RecordingDetailPage = lazy(() => import("@/pages/RecordingDetailPage"));
const CampaignsPage = lazy(() => import("@/pages/CampaignsPage"));
const CampaignCreatePage = lazy(() => import("@/pages/CampaignCreatePage"));
const CampaignDetailPage = lazy(() => import("@/pages/CampaignDetailPage"));
const CampaignEditPage = lazy(() => import("@/pages/CampaignEditPage"));
const FindingsPage = lazy(() => import("@/pages/FindingsPage"));
const ConfigPage = lazy(() => import("@/pages/ConfigPage"));
const CampaignComparePage = lazy(() => import("@/pages/CampaignComparePage"));
const CrawlPage = lazy(() => import("@/pages/CrawlPage"));
const FindingDetailPage = lazy(() => import("@/pages/FindingDetailPage"));
const GRPCPage = lazy(() => import("@/pages/GRPCPage"));
const AutopilotPage = lazy(() => import("@/pages/AutopilotPage"));
const AutopilotTaskPage = lazy(() => import("@/pages/AutopilotTaskPage"));

export const router = createBrowserRouter(
    [
        {
            element: <Layout />,
            children: [
                { index: true, element: <DashboardPage /> },
                { path: "recordings", element: <RecordingsPage /> },
                {
                    path: "crawl",
                    element: (
                        <Suspense fallback={<LoadingSpinner />}>
                            <CrawlPage />
                        </Suspense>
                    ),
                },
                {
                    path: "grpc/*",
                    element: (
                        <Suspense fallback={<LoadingSpinner />}>
                            <GRPCPage />
                        </Suspense>
                    ),
                },
                { path: "recordings/:id", element: <RecordingDetailPage /> },
                { path: "campaigns", element: <CampaignsPage /> },
                { path: "autopilot", element: <AutopilotPage /> },
                { path: "autopilot/:id", element: <AutopilotTaskPage /> },
                { path: "campaigns/new", element: <CampaignCreatePage /> },
                {
                    path: "campaigns/compare",
                    element: (
                        <Suspense fallback={<LoadingSpinner />}>
                            <CampaignComparePage />
                        </Suspense>
                    ),
                },
                { path: "campaigns/:id/edit", element: <CampaignEditPage /> },
                { path: "campaigns/:id", element: <CampaignDetailPage /> },
                { path: "findings", element: <FindingsPage /> },
                {
                    path: "findings/:id",
                    element: (
                        <Suspense fallback={<LoadingSpinner />}>
                            <FindingDetailPage />
                        </Suspense>
                    ),
                },
                { path: "config", element: <ConfigPage /> },
                { path: "*", element: <NotFoundPage /> },
            ],
        },
    ],
    { basename: "/ui" },
);
