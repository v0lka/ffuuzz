import { describe, it, expect, vi, beforeEach } from "vitest";
import { render, screen, within, fireEvent } from "@/test/test-utils";
import Layout from "@/components/Layout";
import { Route, Routes, useLocation } from "react-router-dom";

// The test-utils MemoryRouter uses basename="/ui", so all render calls must
// provide an initial route that starts with the basename.
const ROUTE = { initialEntries: ["/ui"] };

// Mocks

vi.mock("@/hooks/queries", () => ({
    useHealth: vi.fn(),
}));

import { useHealth } from "@/hooks/queries";

// Default mock return value (overridden per test as needed)
beforeEach(() => {
    (useHealth as ReturnType<typeof vi.fn>).mockReturnValue({
        data: { status: "ok" },
        isLoading: false,
        isError: false,
    });
});

// Layout

describe("Layout", () => {
    it("renders the application navigation items", () => {
        render(<Layout />, ROUTE);

        expect(screen.getByText("Overview")).toBeInTheDocument();
        expect(screen.getByText("Saved requests")).toBeInTheDocument();
        expect(screen.getByText("Campaigns")).toBeInTheDocument();
        expect(screen.getByText("Findings")).toBeInTheDocument();
    });

    it("shows confirmed collection activity outside Traffic without submitting commands", async () => {
        const fetcher = vi.spyOn(globalThis, "fetch").mockResolvedValue(new Response(JSON.stringify([
            { id: "11111111-1111-4111-8111-111111111111", kind: "browser", phase: "running" },
            { id: "22222222-2222-4222-8222-222222222222", kind: "crawl", phase: "saving" },
        ])));
        try {
            render(<Layout />, { initialEntries: ["/ui/findings"] });
            const summary = await screen.findByLabelText("Application status: Browser recording");
            expect(summary).toHaveTextContent("+1");
            fireEvent.click(summary);
            expect(screen.getByRole("link", { name: "Browser recording" })).toHaveAttribute("href", "/ui/recordings?browser_session=11111111-1111-4111-8111-111111111111&capture=browser");
            expect(fetcher.mock.calls.some(([url, init]) => url === "/api/v1/traffic/activity" && init?.method === "GET")).toBe(true);
            expect(fetcher.mock.calls.every(([, init]) => init?.method === "GET")).toBe(true);
        } finally { fetcher.mockRestore(); }
    });

    it("reports an unconfirmed browser save as attention even when a crawler is running", async () => {
        const fetcher = vi.spyOn(globalThis, "fetch").mockResolvedValue(new Response(JSON.stringify([
            { id: "11111111-1111-4111-8111-111111111111", kind: "browser", phase: "attention" },
            { id: "22222222-2222-4222-8222-222222222222", kind: "crawl", phase: "running" },
        ])));
        try {
            render(<Layout />, { initialEntries: ["/ui/findings"] });
            const summary = await screen.findByLabelText("Application status: Browser capture needs attention");
            fireEvent.click(summary);
            expect(screen.getByRole("link", { name: "Browser capture needs attention" })).toHaveAttribute("href", "/ui/recordings?browser_session=11111111-1111-4111-8111-111111111111&capture=browser");
            expect(screen.queryByText("2 processes")).toBeNull();
        } finally { fetcher.mockRestore(); }
    });

    it("navigation items are links with correct text labels", () => {
        render(<Layout />, ROUTE);

        const dashboardLink = screen.getByText("Overview").closest("a");
        const recordingsLink = screen.getByText("Saved requests").closest("a");
        const campaignsLink = screen.getByText("Campaigns").closest("a");
        const findingsLink = screen.getByText("Findings").closest("a");

        expect(dashboardLink).toBeInTheDocument();
        expect(recordingsLink).toBeInTheDocument();
        expect(campaignsLink).toBeInTheDocument();
        expect(findingsLink).toBeInTheDocument();

        // Verify hrefs are correct (with /ui basename prefix)
        expect(dashboardLink?.getAttribute("href")).toBe("/ui");
        expect(recordingsLink?.getAttribute("href")).toBe("/ui/recordings");
        expect(campaignsLink?.getAttribute("href")).toBe("/ui/campaigns");
        expect(findingsLink?.getAttribute("href")).toBe("/ui/findings");
    });

    // Health indicator

    it("uses one application status instead of a separate health indicator", () => {
        render(<Layout />, ROUTE);

        expect(screen.getByLabelText(/^Application status:/)).toBeInTheDocument();
        expect(screen.queryByText("Healthy")).toBeNull();
    });

    it("keeps a successful connection check in status details", () => {
        (useHealth as ReturnType<typeof vi.fn>).mockReturnValue({
            data: { status: "ok" },
            isLoading: false,
            isError: false,
        });

        render(<Layout />, ROUTE);

        fireEvent.click(screen.getByLabelText(/^Application status:/));
        expect(screen.getByText("Server connection: Available")).toBeVisible();
        expect(screen.queryByText("Healthy")).toBeNull();
    });

    it("makes a server health problem visible in the shared status", () => {
        (useHealth as ReturnType<typeof vi.fn>).mockReturnValue({
            data: { status: "error" },
            isLoading: false,
            isError: false,
        });

        render(<Layout />, ROUTE);

        expect(screen.getByLabelText("Application status: Server needs attention")).toBeVisible();
        expect(screen.queryByText("Healthy")).not.toBeInTheDocument();
    });

    it("does not report a non-ok health response as idle", () => {
        (useHealth as ReturnType<typeof vi.fn>).mockReturnValue({
            data: { status: "degraded" },
            isLoading: false,
            isError: false,
        });

        render(<Layout />, ROUTE);

        expect(screen.getByLabelText("Application status: Server needs attention")).toBeVisible();
        expect(screen.queryByText("Healthy")).not.toBeInTheDocument();
    });

    // Content area

    it("renders the content area with Outlet", () => {
        render(<Layout />, ROUTE);

        // The main content area is a <main> element
        const main = screen.getByRole("main");
        expect(main).toBeInTheDocument();
    });

    it("renders the FFUUZZ brand in the header", () => {
        render(<Layout />, ROUTE);

        expect(screen.getByRole("link", { name: "FFUUZZ overview" })).toHaveTextContent("FFUUZZ");
    });
});

    it("restores the persisted theme after remounting", async () => {
        localStorage.setItem("ffuuzz-theme", "light");
        const view = render(<Layout />, ROUTE);
        expect(document.documentElement).toHaveAttribute("data-theme", "light");
        view.unmount();
        document.documentElement.setAttribute("data-theme", "dark");
        render(<Layout />, ROUTE);
        expect(document.documentElement).toHaveAttribute("data-theme", "light");
    });


describe("workflow navigation", () => {
    it.each([
        ["/recordings/record-1?offset=20#exchange", "Saved requests", "/ui/recordings"],
        ["/crawl?id=job-1", "Crawl", "/ui/crawl"],
        ["/recordings?capture=browser&browser_session=session-1", "Browser", "/ui/recordings?capture=browser"],
        ["/recordings?capture=import", "Import", "/ui/recordings?capture=import"],
        ["/recordings?capture=proxy", "Proxy", "/ui/recordings?capture=proxy"],
        ["/grpc/schemas/schema-1", "Traffic", "/ui/grpc/recordings"],
        ["/grpc/operations/receipt-1", "Traffic", "/ui/grpc/recordings"],
        ["/campaigns/run-1?campaign_run=run-2", "Campaigns", "/ui/campaigns"],
        ["/campaigns/compare?id=a&id=b", "Campaigns", "/ui/campaigns"],
        ["/grpc/campaigns/run-1", "Campaigns", "/ui/grpc/campaigns"],
        ["/findings/finding-1#review", "Findings", "/ui/findings"],
        ["/grpc/findings/finding-1", "Findings", "/ui/grpc/findings"],
        ["/autopilot", "Autopilot", "/ui/autopilot"],
        ["/autopilot/task-1?view=plan#task-team", "Autopilot", "/ui/autopilot"],
    ])("groups %s without redirecting or rewriting its parameters", (path, label, href) => {
        function CurrentLocation() {
            const location = useLocation();
            return <output aria-label="Current URL">{location.pathname}{location.search}{location.hash}</output>;
        }
        render(<><Layout /><CurrentLocation /></>, { initialEntries: [`/ui${path}`] });
        const navigation = within(screen.getByRole("navigation", { name: "Main workflow" }));
        const global = label === "Saved requests" || !path.startsWith("/grpc") && label === "Findings";
        const active = (global ? screen : navigation).getByRole("link", { name: label });
        expect(active).toHaveAttribute("aria-current", "page");
        expect(active).toHaveAttribute("href", href);
        expect(navigation.getAllByRole("link").filter(link => link.getAttribute("aria-current"))).toEqual(global ? [] : [active]);
        if (!path.startsWith("/grpc") && !global) expect(screen.getByRole("link", { name: "Saved requests" })).not.toHaveAttribute("aria-current");
        expect(screen.getByLabelText("Current URL")).toHaveTextContent(path);
    });

    it.each([
        ["/recordings/record-1?offset=20", "HTTP"],
        ["/crawl?id=job-1", "HTTP"],
        ["/grpc/schemas/schema-1", "gRPC"],
        ["/grpc/operations/receipt-1", "gRPC"],
    ])("separates protocol navigation from collection tools on %s", (path, selected) => {
        render(<Layout />, { initialEntries: [`/ui${path}`] });
        const navigation = within(screen.getByRole("navigation", { name: "Section navigation" }));
        expect(navigation.getAllByRole("link")).toHaveLength(2);
        expect(navigation.getByRole("link", { name: "HTTP" })).toHaveAttribute("href", "/ui/recordings");
        expect(navigation.getByRole("link", { name: "gRPC" })).toHaveAttribute("href", "/ui/grpc/recordings");
        expect(navigation.getByRole("link", { name: selected })).toHaveAttribute("aria-current", "page");
    });

    it("keeps Autopilot in the main workflow navigation", () => {
        render(<Layout />, { initialEntries: ["/ui/autopilot/task-1"] });
        const primary = within(screen.getByRole("navigation", { name: "Main workflow" }));
        expect(primary.getAllByRole("link").map(link => link.textContent)).toEqual(["Browser", "Crawl", "Import", "Proxy", "Autopilot", "Campaigns"]);
        expect(primary.getByRole("link", { name: "Autopilot" })).toHaveAttribute("aria-current", "page");
        expect(screen.queryByRole("navigation", { name: "Section navigation" })).not.toBeInTheDocument();
        expect(within(screen.getByRole("navigation", { name: "Application navigation" })).queryByRole("link", { name: /Autopilot/ })).not.toBeInTheDocument();
    });

    it("keeps HTTP and native gRPC campaign screens separate", () => {
        render(<Layout />, { initialEntries: ["/ui/grpc/campaigns/campaign-1"] });
        const navigation = within(screen.getByRole("navigation", { name: "Section navigation" }));
        expect(navigation.getByRole("link", { name: "HTTP" })).toHaveAttribute("href", "/ui/campaigns");
        expect(navigation.getByRole("link", { name: "gRPC" })).toHaveAttribute("href", "/ui/grpc/campaigns");
        expect(navigation.getByRole("link", { name: "gRPC" })).toHaveAttribute("aria-current", "page");
    });

    it("keeps an outlet draft and expanded API credential form while changing theme", () => {
        render(<Routes><Route element={<Layout />}><Route path="recordings" element={<input aria-label="Page draft" defaultValue="" />} /></Route></Routes>, { initialEntries: ["/ui/recordings"] });
        fireEvent.change(screen.getByLabelText("Page draft"), { target: { value: "unsaved draft" } });
        fireEvent.click(screen.getByRole("button", { name: "API access" }));
        fireEvent.change(screen.getByLabelText("API token"), { target: { value: "unsaved token" } });
        fireEvent.click(screen.getByRole("button", { name: "Toggle theme" }));
        expect(screen.getByLabelText("Page draft")).toHaveValue("unsaved draft");
        expect(screen.getByLabelText("API token")).toHaveValue("unsaved token");
        expect(screen.getAllByLabelText("API token")).toHaveLength(1);
    });
});


it("keeps header findings in the native gRPC context and identifies the HTTP-only Autopilot", () => {
    render(<Layout />, { initialEntries: ["/ui/grpc/findings/finding-1"] });
    const header = within(screen.getByRole("navigation", { name: "Application navigation" }));
    expect(header.getByRole("link", { name: "Findings · gRPC" })).toHaveAttribute("href", "/ui/grpc/findings");
    expect(header.getByRole("link", { name: "Findings · gRPC" })).toHaveAttribute("aria-current", "page");
    expect(header.queryByRole("link", { name: /^Findings$/ })).toBeNull();
    const workflow = within(screen.getByRole("navigation", { name: "Main workflow" }));
    expect(workflow.getByRole("link", { name: /^Findings$/ })).toHaveAttribute("href", "/ui/grpc/findings");
    expect(workflow.getByRole("link", { name: "Autopilot · HTTP" })).toHaveAttribute("href", "/ui/autopilot");
});
