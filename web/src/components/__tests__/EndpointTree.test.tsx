import { describe, it, expect, vi, beforeEach } from "vitest";
import { render, screen, fireEvent, within } from "@/test/test-utils";
import userEvent from "@testing-library/user-event";
import { EndpointTree } from "@/components/EndpointTree";
import type { EndpointFilter } from "@/components/EndpointTree";
import type { Campaign, CampaignStatus, TreeOrigin } from "@/types/api";

// The test-utils MemoryRouter uses basename="/ui", so all render calls must
// provide an initial route that starts with the basename.
const ROUTE = { initialEntries: ["/ui"] };

// Mock hooks

const mockDeleteMutate = vi.fn();
const mockAddToCampaignMutate = vi.fn();

vi.mock("@/hooks/queries", async () => {
    const actual = await vi.importActual<typeof import("@/hooks/queries")>(
        "@/hooks/queries",
    );
    return {
        ...actual,
        useRecordingsTree: vi.fn(),
        useDeleteRecordingsByPrefix: () => ({ mutate: mockDeleteMutate }),
        useCampaignChoices: vi.fn(),
        useAddRecordingsToCampaign: () => ({
            mutate: mockAddToCampaignMutate,
        }),
    };
});

// Helpers

async function setupImportMocks() {
    const mod = await import("@/hooks/queries");
    return {
        useRecordingsTree: vi.mocked(mod.useRecordingsTree),
        useCampaignChoices: vi.mocked(mod.useCampaignChoices),
    };
}

/** Return a UseQueryResult mock. Cast `as any` because strict TanStack Query types require many internal fields. */
function queryResult<T>(data: T) {
    return {
        data,
        isLoading: false,
        isError: false,
        error: null,
        isPending: false,
        isSuccess: true,
        dataUpdatedAt: 0,
        errorUpdatedAt: 0,
        failureCount: 0,
        failureReason: null,
        isFetched: true,
        isFetchedAfterMount: true,
        isFetching: false,
        isRefetching: false,
        isLoadingError: false,
        isPaused: false,
        isPlaceholderData: false,
        isRefetchError: false,
        isStale: false,
        status: "success" as const,
        refetch: vi.fn(),
        remove: vi.fn(),
        fetchStatus: "idle" as const,
        promise: Promise.resolve(data),
    } as any;
}

// Choice queries retain pages independently from the merged endpoint tree.
function campaignResult(data: Campaign[]) {
    return { ...queryResult({ pages: [data], pageParams: [0] }), hasNextPage: false };
}

// Tree data fixtures

const originA: TreeOrigin = {
    origin: "example.com:443",
    scheme: "https",
    host: "example.com",
    port: 443,
    recording_count: 5,
    paths: [],
};

const originB: TreeOrigin = {
    origin: "test.com:80",
    scheme: "http",
    host: "test.com",
    port: 80,
    recording_count: 3,
    paths: [],
};

const originWithPaths: TreeOrigin = {
    origin: "example.com:443",
    scheme: "https",
    host: "example.com",
    port: 443,
    recording_count: 5,
    paths: [
        {
            segment: "api",
            full_path: "/api",
            recording_count: 3,
            children: [
                {
                    segment: "v1",
                    full_path: "/api/v1",
                    recording_count: 1,
                    children: [],
                },
            ],
        },
    ],
};

// Tests

describe("EndpointTree", () => {
    it("windows an expanded large origin and selects the exact endpoint at its tail", async () => {
        const mocks = await setupImportMocks();
        const paths = Array.from({ length: 2200 }, (_, index) => ({ segment: `item-${index}`, full_path: `/item-${index}`, recording_count: 1, children: [] }));
        localStorage.setItem("ffuuzz:tree-expanded", JSON.stringify([originWithPaths.origin]));
        mocks.useRecordingsTree.mockReturnValue(queryResult([{ ...originWithPaths, paths }]));
        mocks.useCampaignChoices.mockReturnValue(campaignResult([]));
        const changed = vi.fn();
        render(<EndpointTree activeFilter={null} onFilterChange={changed} />, ROUTE);
        const list = screen.getByRole("list", { name: "Recorded endpoints" });
        expect(within(list).getAllByRole("listitem").length).toBeLessThan(35);
        fireEvent.scroll(list, { target: { scrollTop: 2201 * 28 - 384 } });
        fireEvent.click(screen.getByRole("button", { name: "item-2199" }));
        expect(changed).toHaveBeenCalledWith({ scheme: "https", host: "example.com", port: 443, pathPrefix: "/item-2199" });
    });
    let onFilterChange: (filter: EndpointFilter | null) => void;

    beforeEach(async () => {
        vi.clearAllMocks();
        onFilterChange = vi.fn() as any;
        const { useRecordingsTree, useCampaignChoices } = await setupImportMocks();
        useRecordingsTree.mockReturnValue(queryResult([]));
        useCampaignChoices.mockReturnValue(campaignResult([]));
    });

    // Layout changes at the same visible-row threshold used by the real scroll window.
    it.each([999, 1000])("preserves the layout boundary with %i paths plus their origin", async count => {
        const { useRecordingsTree } = await setupImportMocks();
        localStorage.setItem("ffuuzz:tree-expanded", JSON.stringify([originA.origin]));
        useRecordingsTree.mockReturnValue(queryResult([{ ...originA, paths: Array.from({ length: count }, (_, index) => ({ segment: `p-${index}`, full_path: `/p-${index}`, recording_count: 1, children: [] })) }]));
        render(<EndpointTree onFilterChange={onFilterChange} activeFilter={null} />, ROUTE);
        expect(screen.queryByRole("list", { name: "Recorded endpoints" }) !== null).toBe(count === 1000);
        if (count === 999) expect(screen.getByText("p-998")).toBeInTheDocument();
        else expect(screen.queryByText("p-999")).not.toBeInTheDocument();
    });

    it.each([false, true].flatMap(windowed => ["{Enter}", " "].map(key => ({ windowed, key }))))(
        "selects and clears an endpoint with the keyboard (windowed=$windowed, key=$key)",
        async ({ windowed, key }) => {
            const { useRecordingsTree } = await setupImportMocks();
            localStorage.setItem("ffuuzz:tree-expanded", JSON.stringify([originA.origin]));
            useRecordingsTree.mockReturnValue(queryResult([{
                ...originWithPaths,
                paths: [
                    ...originWithPaths.paths,
                    ...Array.from({ length: windowed ? 1000 : 0 }, (_, index) => ({
                        segment: `other-${index}`,
                        full_path: `/other-${index}`,
                        recording_count: 1,
                        children: [],
                    })),
                ],
            }]));
            const filter = { scheme: "https", host: "example.com", port: 443, pathPrefix: "/api" };
            const view = render(<EndpointTree onFilterChange={onFilterChange} activeFilter={null} />, ROUTE);
            const user = userEvent.setup();
            const select = screen.getByRole("button", { name: "api" });
            for (let index = 0; index < 12 && document.activeElement !== select; index++) await user.tab();
            expect(select).toHaveFocus();
            expect(select).toHaveAttribute("aria-pressed", "false");
            await user.keyboard(key);
            expect(onFilterChange).toHaveBeenCalledExactlyOnceWith(filter);

            view.rerender(<EndpointTree onFilterChange={onFilterChange} activeFilter={filter} />);
            vi.mocked(onFilterChange).mockClear();
            expect(select).toHaveAttribute("aria-pressed", "true");
            await user.keyboard(key);
            expect(onFilterChange).toHaveBeenCalledExactlyOnceWith(null);
        },
    );

    it.each([false, true])("closes the prefix menu when selecting a row (windowed=%s)", async windowed => {
        const { useRecordingsTree } = await setupImportMocks();
        localStorage.setItem("ffuuzz:tree-expanded", JSON.stringify([originA.origin]));
        useRecordingsTree.mockReturnValue(queryResult([{
            ...originWithPaths,
            paths: [
                ...originWithPaths.paths,
                ...Array.from({ length: windowed ? 1000 : 0 }, (_, index) => ({
                    segment: `other-${index}`, full_path: `/other-${index}`, recording_count: 1, children: [],
                })),
            ],
        }]));
        render(<EndpointTree onFilterChange={onFilterChange} activeFilter={null} />, ROUTE);
        const label = screen.getByText("api");
        fireEvent.contextMenu(label, { clientX: 100, clientY: 200 });
        expect(screen.getByRole("button", { name: /^Delete$/ })).toBeInTheDocument();
        await userEvent.click(label);
        expect(onFilterChange).toHaveBeenCalledExactlyOnceWith({ scheme: "https", host: "example.com", port: 443, pathPrefix: "/api" });
        expect(screen.queryByRole("button", { name: /^Delete$/ })).not.toBeInTheDocument();
    });

    // Root identity, expansion and prefix writes must survive either layout.
    it.each([false, true])("keeps row interactions and server prefix actions with windowing=%s", async windowed => {
        const { useRecordingsTree, useCampaignChoices } = await setupImportMocks();
        const origin: TreeOrigin = { ...originWithPaths, recording_count: 0, paths: [
            { segment: "", full_path: "/", recording_count: 0, children: [] },
            ...originWithPaths.paths,
            ...Array.from({ length: windowed ? 1000 : 0 }, (_, index) => ({ segment: `other-${index}`, full_path: `/other-${index}`, recording_count: 1, children: [] })),
        ] };
        localStorage.setItem("ffuuzz:tree-expanded", JSON.stringify([origin.origin, origin.origin + "/api"]));
        useRecordingsTree.mockReturnValue(queryResult([origin]));
        useCampaignChoices.mockReturnValue(campaignResult([{ id: "saved", name: "Saved campaign", status: "CREATED" } as Campaign]));
        render(<EndpointTree onFilterChange={onFilterChange} activeFilter={{ scheme: "https", host: "example.com", port: 443, pathPrefix: "/" }} />, ROUTE);
        const root = screen.getByText("/"), row = root.parentElement!;
        expect(row).toHaveClass("bg-base-300");
        expect(row.style.paddingLeft).toBe(windowed ? "8px" : "0.5rem");
        expect(row.style.marginLeft).toBe(windowed ? "" : "0.75rem");
        expect(row.querySelector(".badge")?.textContent ?? null).toBe(windowed ? "0" : null);
        expect(screen.getByText(origin.origin).parentElement!.querySelector(".badge")).toHaveTextContent("0");
        if (windowed) expect(root).toHaveAttribute("aria-pressed", "true");
        fireEvent.click(row);
        expect(onFilterChange).toHaveBeenCalledTimes(windowed ? 0 : 1);
        vi.mocked(onFilterChange).mockClear(); fireEvent.click(root);
        expect(onFilterChange).toHaveBeenCalledExactlyOnceWith(null);
        vi.mocked(onFilterChange).mockClear(); fireEvent.click(screen.getByText(origin.origin));
        expect(onFilterChange).toHaveBeenCalledExactlyOnceWith({ scheme: "https", host: "example.com", port: 443, pathPrefix: "" });
        vi.mocked(onFilterChange).mockClear(); fireEvent.click(screen.getByRole("button", { name: "Collapse /api" }));
        expect(onFilterChange).not.toHaveBeenCalled(); expect(screen.queryByText("v1")).not.toBeInTheDocument();
        expect(screen.getByRole("button", { name: "Expand /api" })).toHaveAttribute("aria-expanded", "false");
        fireEvent.click(screen.getByRole("button", { name: "Expand /api" }));
        expect(screen.getByText("v1").parentElement!.style.paddingLeft).toBe(windowed ? "16px" : "1rem");
        expect(JSON.parse(localStorage.getItem("ffuuzz:tree-expanded")!)).toContain(origin.origin + "/api");
        fireEvent.contextMenu(root, { clientX: 100, clientY: 200 });
        fireEvent.click(screen.getByText("Add matching recordings")); fireEvent.click(screen.getByText("Saved campaign"));
        expect(mockAddToCampaignMutate).toHaveBeenCalledExactlyOnceWith({ campaignId: "saved", filter: { scheme: "https", host: "example.com", port: 443, path_prefix: "/" } });
        fireEvent.contextMenu(root, { clientX: 100, clientY: 200 }); fireEvent.click(screen.getByText("Delete"));
        const dialog = document.querySelector("dialog")!;
        expect(dialog).toHaveTextContent("including matches outside the loaded pages");
        fireEvent.click(within(dialog).getByText("Delete"));
        expect(mockDeleteMutate).toHaveBeenCalledExactlyOnceWith({ scheme: "https", host: "example.com", port: 443, path_prefix: "/" });
    });


    it("shows 'No endpoints' when tree is an empty array", async () => {
        const { useRecordingsTree } = await setupImportMocks();
        useRecordingsTree.mockReturnValue(queryResult([]));

        render(
            <EndpointTree onFilterChange={onFilterChange} activeFilter={null} />,
            ROUTE,
        );

        expect(screen.getByText("No endpoints")).toBeInTheDocument();
    });


    it("shows 'No endpoints' when tree is undefined", async () => {
        const { useRecordingsTree } = await setupImportMocks();
        useRecordingsTree.mockReturnValue(queryResult(undefined));

        render(
            <EndpointTree onFilterChange={onFilterChange} activeFilter={null} />,
            ROUTE,
        );

        expect(screen.getByText("No endpoints")).toBeInTheDocument();
    });


    it("renders origin nodes with globe icon and recording count badge", async () => {
        const { useRecordingsTree } = await setupImportMocks();
        useRecordingsTree.mockReturnValue(
            queryResult([originA, originB]),
        );

        render(
            <EndpointTree onFilterChange={onFilterChange} activeFilter={null} />,
            ROUTE,
        );

        // Origin labels
        expect(screen.getByText("example.com:443")).toBeInTheDocument();
        expect(screen.getByText("test.com:80")).toBeInTheDocument();

        // Recording count badges are in the same row as the origin label
        const rowA = screen.getByText("example.com:443").closest("div")!;
        const rowB = screen.getByText("test.com:80").closest("div")!;

        expect(within(rowA).getByText("5")).toBeInTheDocument();
        expect(within(rowB).getByText("3")).toBeInTheDocument();

        // Globe icons (lucide svg)
        const svgsInRowA = rowA.querySelectorAll("svg");
        const svgsInRowB = rowB.querySelectorAll("svg");
        expect(svgsInRowA.length).toBeGreaterThan(0);
        expect(svgsInRowB.length).toBeGreaterThan(0);
    });


    it("clicking origin calls onFilterChange with correct EndpointFilter", async () => {
        const { useRecordingsTree } = await setupImportMocks();
        useRecordingsTree.mockReturnValue(
            queryResult([originA]),
        );

        render(
            <EndpointTree onFilterChange={onFilterChange} activeFilter={null} />,
            ROUTE,
        );

        const originEl = screen.getByText("example.com:443");
        await userEvent.click(originEl);

        expect(onFilterChange).toHaveBeenCalledWith<[EndpointFilter]>({
            scheme: "https",
            host: "example.com",
            port: 443,
            pathPrefix: "",
        });
    });


    it("clicking the same active origin again calls onFilterChange(null)", async () => {
        const { useRecordingsTree } = await setupImportMocks();
        useRecordingsTree.mockReturnValue(
            queryResult([originA]),
        );

        const activeFilter: EndpointFilter = {
            scheme: "https",
            host: "example.com",
            port: 443,
            pathPrefix: "",
        };

        render(
            <EndpointTree
                onFilterChange={onFilterChange}
                activeFilter={activeFilter}
            />,
            ROUTE,
        );

        const originEl = screen.getByText("example.com:443");
        await userEvent.click(originEl);

        expect(onFilterChange).toHaveBeenCalledWith(null);
    });


    it("expanding origin shows chevron change and reveals path children", async () => {
        const { useRecordingsTree } = await setupImportMocks();
        useRecordingsTree.mockReturnValue(
            queryResult([originWithPaths]),
        );

        render(
            <EndpointTree onFilterChange={onFilterChange} activeFilter={null} />,
            ROUTE,
        );

        // Path children are not visible initially
        expect(screen.queryByText("api")).not.toBeInTheDocument();

        // Click the chevron (role="button" span inside the origin row)
        const expandButton = screen.getByRole("button", { name: "Expand example.com:443" });
        await userEvent.click(expandButton);

        // Path children now visible
        expect(screen.getByText("api")).toBeInTheDocument();
    });


    it("persists expanded state to localStorage across re-mounts", async () => {
        const { useRecordingsTree } = await setupImportMocks();
        useRecordingsTree.mockReturnValue(
            queryResult([originWithPaths]),
        );

        const { unmount } = render(
            <EndpointTree onFilterChange={onFilterChange} activeFilter={null} />,
            ROUTE,
        );

        const expandButton = screen.getByRole("button", { name: "Expand example.com:443" });
        await userEvent.click(expandButton);
        expect(screen.getByText("api")).toBeInTheDocument();

        expect(localStorage.getItem("ffuuzz:tree-expanded")).toContain(
            "example.com:443",
        );

        unmount();

        render(
            <EndpointTree onFilterChange={onFilterChange} activeFilter={null} />,
            ROUTE,
        );

        expect(screen.getByText("api")).toBeInTheDocument();
    });


    it("right-click shows context menu with 'Add matching recordings' and 'Delete'", async () => {
        const { useRecordingsTree } = await setupImportMocks();
        useRecordingsTree.mockReturnValue(
            queryResult([originA]),
        );

        render(
            <EndpointTree onFilterChange={onFilterChange} activeFilter={null} />,
            ROUTE,
        );

        const originEl = screen.getByText("example.com:443");
        fireEvent.contextMenu(originEl, { clientX: 100, clientY: 200 });

        // Context menu should be visible with both items
        expect(
            screen.getByText("Add matching recordings"),
        ).toBeInTheDocument();
        expect(screen.getByText("Delete")).toBeInTheDocument();
        const add = screen.getByRole("button", { name: "Add matching recordings" });
        fireEvent.mouseEnter(add.parentElement!);
        expect(add).toHaveAttribute("aria-expanded", "true");
        fireEvent.click(add);
        expect(add).toHaveAttribute("aria-expanded", "true");
        expect(screen.getByRole("button", { name: "+ Create campaign" })).toBeVisible();
    });


    it("clicking 'Delete' in context menu opens ConfirmDialog", async () => {
        const { useRecordingsTree } = await setupImportMocks();
        useRecordingsTree.mockReturnValue(
            queryResult([originA]),
        );

        render(
            <EndpointTree onFilterChange={onFilterChange} activeFilter={null} />,
            ROUTE,
        );

        // Open context menu
        const originEl = screen.getByText("example.com:443");
        fireEvent.contextMenu(originEl, { clientX: 100, clientY: 200 });

        // Click "Delete"
        const deleteButton = screen.getByText("Delete");
        await userEvent.click(deleteButton);

        // ConfirmDialog appears
        expect(screen.getByText("Delete Recordings")).toBeInTheDocument();
        expect(
            screen.getByText(
                /Delete all recordings for "example.com:443"/,
            ),
        ).toBeInTheDocument();
    });


    it("ConfirmDialog confirm triggers deleteMutation.mutate and calls onFilterChange(null)", async () => {
        const { useRecordingsTree } = await setupImportMocks();
        useRecordingsTree.mockReturnValue(
            queryResult([originA]),
        );

        render(
            <EndpointTree onFilterChange={onFilterChange} activeFilter={null} />,
            ROUTE,
        );

        // Open context menu
        const originEl = screen.getByText("example.com:443");
        fireEvent.contextMenu(originEl, { clientX: 100, clientY: 200 });

        // Click "Delete" to open ConfirmDialog
        await userEvent.click(screen.getByText("Delete"));

        // Scope the confirmation lookup to the opened dialog.
        const dialog = document.querySelector("dialog")!;
        const confirmButton = within(dialog).getByText("Delete");
        await userEvent.click(confirmButton);

        expect(mockDeleteMutate).toHaveBeenCalledWith({
            scheme: "https",
            host: "example.com",
            port: 443,
            path_prefix: undefined,
        });
        expect(onFilterChange).toHaveBeenCalledWith(null);
    });
    it("shows the root of an IPv6 origin and preserves its selection and deletion filters", async () => {
        const { useRecordingsTree } = await setupImportMocks();
        const origin: TreeOrigin = {
            origin: "http://[::1]:80", scheme: "http", host: "::1", port: 80, recording_count: 2,
            paths: [{ segment: "", full_path: "/", recording_count: 2, children: [] }],
        };
        useRecordingsTree.mockReturnValue(queryResult([origin]));
        localStorage.setItem("ffuuzz:tree-expanded", JSON.stringify([origin.origin]));
        render(<EndpointTree onFilterChange={onFilterChange} activeFilter={null} />, ROUTE);
        expect(screen.getByText(origin.origin)).toBeInTheDocument();
        const root = screen.getByText("/");
        await userEvent.click(root);
        expect(onFilterChange).toHaveBeenCalledWith({ scheme: "http", host: "::1", port: 80, pathPrefix: "/" });
        fireEvent.contextMenu(root, { clientX: 100, clientY: 200 });
        await userEvent.click(screen.getByText("Delete"));
        const dialog = document.querySelector("dialog")!;
        await userEvent.click(within(dialog).getByText("Delete"));
        expect(mockDeleteMutate).toHaveBeenCalledWith({ scheme: "http", host: "::1", port: 80, path_prefix: "/" });
    });
});

it("offers only editable campaigns when adding recordings", async () => {
    const { useRecordingsTree, useCampaignChoices } = await setupImportMocks();
    useRecordingsTree.mockReturnValue(queryResult([originA]));
    const statuses: CampaignStatus[] = ["CREATED", "STARTING", "RUNNING", "STOPPING", "STOPPED", "FINISHED", "FAILED"];
    useCampaignChoices.mockReturnValue(campaignResult(statuses.map((status) => ({ id: status, name: status, status }) as Campaign)));
    render(<EndpointTree onFilterChange={vi.fn()} activeFilter={null} />, ROUTE);
    fireEvent.contextMenu(screen.getByText("example.com:443"), { clientX: 100, clientY: 200 });
    fireEvent.click(screen.getByText("Add matching recordings"));
    for (const status of statuses) {
        const editable = ["CREATED", "STOPPED", "FINISHED", "FAILED"].includes(status);
        expect(screen.queryByText(status) !== null).toBe(editable);
    }
});
