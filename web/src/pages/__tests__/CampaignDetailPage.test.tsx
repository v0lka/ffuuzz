import { describe, it, expect, vi, beforeEach } from "vitest";
import { act, fireEvent, render, screen } from "@/test/test-utils";
import userEvent from "@testing-library/user-event";
import CampaignDetailPage from "@/pages/CampaignDetailPage";
import { ApiClientError } from "@/api/client";

// Route constant (MemoryRouter basename="/ui")

vi.mock("@/components/CampaignAnalysisJobs", () => ({ CampaignAnalysisJobs: () => <div>Batch analysis jobs</div> }));

const ROUTE = { initialEntries: ["/ui"] };

// Mutation fns

const startMutate = vi.fn();
const stopMutate = vi.fn();

// Mock react-router-dom: override useParams

vi.mock("react-router-dom", async () => {
    const actual = await vi.importActual<typeof import("react-router-dom")>(
        "react-router-dom",
    );
    return {
        ...actual,
        useParams: () => ({ id: "c1" }),
    };
});

// Mock hooks/queries

vi.mock("@/hooks/queries", async () => {
    const actual = await vi.importActual<typeof import("@/hooks/queries")>(
        "@/hooks/queries",
    );
    return {
        ...actual,
        useCampaign: vi.fn(),
        useCampaignConfig: vi.fn(),
        useCampaignStats: vi.fn(),
        useCampaignFindings: vi.fn(),
        useStartCampaign: vi.fn(() => ({
            mutate: startMutate,
            isPending: false,
        })),
        useStopCampaign: vi.fn(() => ({
            mutate: stopMutate,
            isPending: false,
        })),
    };
});

// Mock useSSE

const streamResult = { isConnected: false, error: null, connectionState: "waiting" as const, retryAt: null, retry: vi.fn() };

vi.mock("@/hooks/useSSE", () => ({
    useCampaignStream: vi.fn(() => streamResult),
}));

// Helpers

/** Minimal query-result-like object returned by react-query hooks */
function qResult<T>(
    data: T,
    overrides?: Partial<{ isLoading: boolean; error: Error | null }>,
) {
    return { data, isLoading: false, error: null, ...overrides } as any;
}

async function setupMocks() {
    const queriesMod = await import("@/hooks/queries");
    const sseMod = await import("@/hooks/useSSE");
    return {
        useCampaign: vi.mocked(queriesMod.useCampaign),
        useCampaignConfig: vi.mocked(queriesMod.useCampaignConfig),
        useCampaignStats: vi.mocked(queriesMod.useCampaignStats),
        useCampaignFindings: vi.mocked(queriesMod.useCampaignFindings),
        useCampaignStream: vi.mocked(sseMod.useCampaignStream),
    };
}

// Fixtures

const mockCampaign = {
    id: "c1",
    name: "Test Campaign",
    status: "CREATED" as const,
    created_at: "2024-01-01T00:00:00Z",
    updated_at: "2024-01-01T00:00:00Z",
    recording_ids: ["rec1", "rec2"],
};

const mockRunningCampaign = {
    ...mockCampaign,
    status: "RUNNING" as const,
};

const mockConfig = {
    target: { base_url: "https://example.com" },
    limits: {
        workers: 4,
        rps: 100,
        max_tests: 1000,
        duration_sec: 60,
        req_timeout_ms: 5000,
    },
    mutations: {
        path_query: true,
        headers: false,
        json_body: true,
        params: true,
        sequence: false,
        intensity: 5,
    },
    anomaly: { detect_5xx: true, latency_multiplier: 3 },
    triage: { confirm_runs: 1, enable_minimization: false },
};

// Tests

describe("CampaignDetailPage", () => {
    beforeEach(async () => {
        vi.clearAllMocks();
        const mocks = await setupMocks();
        // Default: valid campaign with CREATED status
        mocks.useCampaign.mockReturnValue(qResult(mockCampaign));
        mocks.useCampaignConfig.mockReturnValue(qResult(mockConfig));
        mocks.useCampaignStats.mockReturnValue(qResult(null));
        mocks.useCampaignFindings.mockReturnValue(qResult([]));
        mocks.useCampaignStream.mockReturnValue({
            ...streamResult,
            isConnected: false,
            error: null,
        });
    });

    it("retains the report draft while campaign data is temporarily unavailable", async () => {
        const mocks = await setupMocks();
        const view = render(<CampaignDetailPage />, ROUTE);
        await act(async () => {
            fireEvent.click(screen.getByRole("button", { name: "Export report" }));
        });
        fireEvent.click(screen.getByText("Report headings and author"));
        fireEvent.change(screen.getByLabelText("Report title"), { target: { value: "Retained campaign report" } });

        mocks.useCampaign.mockReturnValue(qResult(undefined, { isLoading: true }));
        await act(async () => { view.rerender(<CampaignDetailPage />); });
        expect(screen.getByLabelText("Report title")).toHaveValue("Retained campaign report");

        mocks.useCampaign.mockReturnValue(qResult(mockCampaign));
        await act(async () => { view.rerender(<CampaignDetailPage />); });
        expect(screen.getByLabelText("Report title")).toHaveValue("Retained campaign report");
        expect(screen.getByRole("button", { name: "Download report" })).toBeEnabled();
        expect(startMutate).not.toHaveBeenCalled();
        expect(stopMutate).not.toHaveBeenCalled();
    });

    it("disables Start when the current campaign selection is empty", async () => {
        const { useCampaign } = await setupMocks();
        useCampaign.mockReturnValue(qResult({ ...mockCampaign, recording_ids: undefined, recording_revision: "a".repeat(64) }));
        render(<CampaignDetailPage />, ROUTE);
        expect(screen.getByRole("button", { name: "Start" })).toBeDisabled();
        expect(screen.getByRole("link", { name: "Choose recordings" })).toHaveAttribute("href", "/ui/campaigns/c1/edit#campaign-edit-recordings");
    });


    it("shows loading spinner when campaign is loading", async () => {
        const { useCampaign } = await setupMocks();
        useCampaign.mockReturnValue(
            qResult(undefined as never, { isLoading: true }),
        );

        render(<CampaignDetailPage />, ROUTE);

        expect(
            document.querySelector(".loading-spinner"),
        ).toBeInTheDocument();
        expect(screen.queryByText("Test Campaign")).not.toBeInTheDocument();
    });


    it("shows error when campaign not found", async () => {
        const { useCampaign } = await setupMocks();
        useCampaign.mockReturnValue(
            qResult(undefined as never, {
                error: new ApiClientError(404, { error: "NOT_FOUND", message: "Missing campaign", request_id: "campaign-missing" }),
            }),
        );

        render(<CampaignDetailPage />, ROUTE);

        expect(screen.getByText("Campaign not found")).toBeInTheDocument();
    });


    it("renders campaign name", () => {
        render(<CampaignDetailPage />, ROUTE);
        expect(screen.getByText("Test Campaign")).toBeInTheDocument();
    });


    it("renders campaign status badge", () => {
        render(<CampaignDetailPage />, ROUTE);
        expect(screen.getByText("CREATED")).toBeInTheDocument();
    });


    it('shows "Start" button when status is CREATED', () => {
        render(<CampaignDetailPage />, ROUTE);
        expect(
            screen.getByRole("button", { name: /start/i }),
        ).toBeInTheDocument();
    });


    it('hides "Start" button when status is RUNNING', async () => {
        const { useCampaign } = await setupMocks();
        useCampaign.mockReturnValue(qResult(mockRunningCampaign));

        render(<CampaignDetailPage />, ROUTE);

        expect(
            screen.queryByRole("button", { name: /start/i }),
        ).not.toBeInTheDocument();
    });


    it('shows "Stop" button when status is RUNNING', async () => {
        const { useCampaign } = await setupMocks();
        useCampaign.mockReturnValue(qResult(mockRunningCampaign));

        render(<CampaignDetailPage />, ROUTE);

        expect(
            screen.getByRole("button", { name: /stop/i }),
        ).toBeInTheDocument();
    });


    it("offers explicit ML repair after a rejected start even without saved config metadata", async () => {
        const mocks = await setupMocks(), queries = await import("@/hooks/queries");
        mocks.useCampaignConfig.mockReturnValue(qResult(undefined));
        vi.mocked(queries.useStartCampaign).mockReturnValueOnce(qResult(undefined, { error: new ApiClientError(409, { error: "ML_PAUSED", message: "ML is paused", request_id: "paused-start" }) }));
        render(<CampaignDetailPage />, ROUTE);
        expect(screen.getByRole("link", { name: "Review and disable saved ML settings" })).toHaveAttribute("href", "/ui/campaigns/c1/edit");
        expect(screen.getAllByRole("alert").some(node => node.textContent?.includes("paused-start"))).toBe(true);
        expect(startMutate).not.toHaveBeenCalled();
    });

    it("clicking Start calls startMutation.mutate with campaign id", async () => {
        render(<CampaignDetailPage />, ROUTE);

        const startButton = screen.getByRole("button", { name: /start/i });
        await userEvent.click(startButton);

        expect(startMutate).toHaveBeenCalledWith("c1");
    });


    it("opens saved configuration in Parameters", async () => {
        render(<CampaignDetailPage />, ROUTE);

        const configTab = screen.getByRole("tab", { name: /parameters/i });
        await userEvent.click(configTab);

        // JsonViewer renders a Collapse button when expanded by default
        expect(await screen.findByText("Collapse")).toBeInTheDocument();
    });


    it("shows recording links in Parameters", async () => {
        render(<CampaignDetailPage />, ROUTE);

        const infoTab = screen.getByRole("tab", { name: /parameters/i });
        await userEvent.click(infoTab);

        expect(
            screen.getByRole("link", { name: "rec1" }),
        ).toBeInTheDocument();
        expect(
            screen.getByRole("link", { name: "rec2" }),
        ).toBeInTheDocument();
    });


    it('shows "No findings yet" when findings tab is active and list is empty', () => {
        render(<CampaignDetailPage />, ROUTE);

        // Default tab is "findings", data is empty array
        expect(screen.getByText("No findings yet")).toBeInTheDocument();
    });


    it("does not show SSE indicator when status is not active", () => {
        render(<CampaignDetailPage />, ROUTE);

        expect(screen.queryByText("Live")).not.toBeInTheDocument();
        expect(screen.queryByText("Reconnecting")).not.toBeInTheDocument();
    });


    // Preparation feedback stays separate from replay traffic and retains backend diagnostics.
    it("explains LLM preparation during Starting without an automatic start request", async () => {
        const mocks = await setupMocks();
        mocks.useCampaign.mockReturnValue(qResult({ ...mockCampaign, status: "STARTING" }));
        mocks.useCampaignConfig.mockReturnValue(qResult({ ...mockConfig, mutations: { ...mockConfig.mutations, llm: { enabled: true } } }));
        render(<CampaignDetailPage />, ROUTE);
        expect(screen.getByText(/LLM mutation payloads must be prepared/)).toHaveTextContent("before any target traffic");
        expect(startMutate).not.toHaveBeenCalled(); expect(screen.getByRole("button", { name: "Stop" })).toBeInTheDocument();
    });

    it("preserves the startup error code and request ID alongside preparation guidance", async () => {
        const mocks = await setupMocks();
        mocks.useCampaignConfig.mockReturnValue(qResult({ ...mockConfig, mutations: { ...mockConfig.mutations, llm: { enabled: true } } }));
        const queries = await import("@/hooks/queries");
        vi.mocked(queries.useStartCampaign).mockReturnValueOnce(qResult(undefined, { error: new ApiClientError(400, { error: "START_FAILED", message: "LLM mutation plan invalid", request_id: "preparation-start" }) }));
        render(<CampaignDetailPage />, ROUTE);
        expect(screen.getByRole("alert")).toHaveTextContent("START_FAILED"); expect(screen.getByRole("alert")).toHaveTextContent("preparation-start");
        expect(screen.getByText(/LLM mutation payloads must be prepared/)).toHaveTextContent("rejected plan stops startup"); expect(startMutate).not.toHaveBeenCalled();
    });

    it('shows SSE "Live" indicator when isConnected and status is RUNNING', async () => {
        const { useCampaign, useCampaignStream } = await setupMocks();
        useCampaign.mockReturnValue(qResult(mockRunningCampaign));
        useCampaignStream.mockReturnValue({
            ...streamResult,
            isConnected: true,
            error: null,
        });

        render(<CampaignDetailPage />, ROUTE);

        expect(screen.getByText("Live")).toBeInTheDocument();
    });
});

    it("resumes stats polling when an active campaign loses its stream", async () => {
        const mocks = await setupMocks();
        mocks.useCampaign.mockReturnValue(qResult(mockRunningCampaign));
        mocks.useCampaignStream.mockReturnValue({ ...streamResult, isConnected: true, connectionState: "live" });
        const view = render(<CampaignDetailPage />, ROUTE);
        expect(mocks.useCampaignStats).toHaveBeenLastCalledWith("c1", false, false);
        mocks.useCampaignStream.mockReturnValue({ ...streamResult, isConnected: false, error: null });
        view.rerender(<CampaignDetailPage />);
        expect(mocks.useCampaignStats).toHaveBeenLastCalledWith("c1", true, 5000);
        expect(mocks.useCampaignFindings).toHaveBeenLastCalledWith("c1", { limit: 20, offset: 0 }, 2000);
    });
