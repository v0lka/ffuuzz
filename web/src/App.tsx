import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { RouterProvider } from "react-router-dom";
import { ErrorBoundary, type FallbackProps } from "react-error-boundary";
import { router } from "./router";
import { isDesktop } from "./desktop";
import { useState } from "react";

export const createAppQueryClient = () =>
    new QueryClient({
        defaultOptions: {
            queries: {
                retry: 1,
                staleTime: 30_000,
                refetchOnWindowFocus: false,
                networkMode: isDesktop() ? "always" : "online",
            },
            mutations: { networkMode: isDesktop() ? "always" : "online" },
        },
    });

function ErrorFallback({ error, resetErrorBoundary }: FallbackProps) {
    return (
        <div className="ff-fatal-screen">
            <div className="ff-fatal-panel min-w-0">
                <p className="ff-page-eyebrow">FFUUZZ / APPLICATION ERROR</p>
                <h1 className="text-2xl font-bold">Something went wrong</h1>
                <p className="text-sm opacity-75 mt-3 mb-4">
                    An unexpected error interrupted this view. Try opening it again.
                </p>
                <pre className="bg-base-200 rounded-box p-4 text-xs mb-4 w-full max-h-72 overflow-auto whitespace-pre-wrap break-all">
                    {error instanceof Error ? error.message : String(error)}
                </pre>
                <button className="btn btn-primary" onClick={resetErrorBoundary}>
                    Try again
                </button>
            </div>
        </div>
    );
}

export default function App() {
    const [queryClient] = useState(createAppQueryClient);
    return (
        <ErrorBoundary FallbackComponent={ErrorFallback}>
            <QueryClientProvider client={queryClient}>
                <RouterProvider router={router} />
            </QueryClientProvider>
        </ErrorBoundary>
    );
}
