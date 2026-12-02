import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { render, screen, fireEvent, act, waitFor } from "@testing-library/react";
import { createMemoryRouter, RouterProvider } from "react-router-dom";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import FindingDetailPage from "@/pages/FindingDetailPage";
import { findingFixture } from "@/test/finding-fixtures";
import { featuresFixture, reviewFixture } from "@/test/assessment-fixtures";
let rows: unknown[], post: (init: RequestInit) => Promise<Response>, fetcher: ReturnType<typeof vi.fn>;
beforeEach(() => {
    rows = [];
    post = async () => {
        throw new Error("Unexpected submission");
    };
    fetcher = vi.fn(async (raw: string, init: RequestInit = {}) => {
        const path = new URL(raw, "https://local.test").pathname;
        if (path.endsWith("/reviews")) return init.method === "POST" ? post(init) : Response.json(rows);
        if (/^\/api\/v1\/findings\/finding-[12]$/.test(path))
            return Response.json({ ...findingFixture, id: path.slice(path.lastIndexOf("/") + 1) });
        if (path.endsWith("/features")) return Response.json({ ...featuresFixture, finding_id: path.split("/")[4] });
        if (path.endsWith("/analyses")) return Response.json([]);
        return new Response(null, { status: 204 });
    });
    vi.stubGlobal("fetch", fetcher);
});
afterEach(() => vi.unstubAllGlobals());
function setup() {
    const client = new QueryClient({
        defaultOptions: { queries: { retry: false, gcTime: 0 }, mutations: { retry: false } },
    });
    const router = createMemoryRouter(
        [
            { path: "/findings/:id", element: <FindingDetailPage /> },
            { path: "/findings", element: <h1>Destination</h1> },
        ],
        { initialEntries: ["/findings/finding-1#review"] },
    );
    render(
        <QueryClientProvider client={client}>
            <RouterProvider router={router} />
        </QueryClientProvider>,
    );
    return router;
}
async function draft() {
    await screen.findByText(/No human review recorded/);
    fireEvent.change(screen.getByLabelText("Human review label"), { target: { value: "unknown" } });
    fireEvent.change(screen.getByLabelText("Review author"), { target: { value: "Synthetic reviewer" } });
    fireEvent.change(screen.getByLabelText("Review reason"), { target: { value: "Private investigation draft" } });
}
function unload() {
    const event = new Event("beforeunload", { cancelable: true });
    window.dispatchEvent(event);
    return event.defaultPrevented;
}
const posts = () => fetcher.mock.calls.filter(([, init]) => init?.method === "POST");
it("warns only before losing a draft, with explicit stay and discard", async () => {
    setup();
    await screen.findByText(/No human review recorded/);
    expect(unload()).toBe(false);
    await draft();
    expect(unload()).toBe(true);
    fireEvent.click(screen.getByRole("link", { name: "Back" }));
    await screen.findByRole("dialog", { name: "Leave this form?" });
    fireEvent.click(screen.getByRole("button", { name: "Stay" }));
    expect(screen.getByLabelText("Review reason")).toHaveValue("Private investigation draft");
    fireEvent.click(screen.getByRole("link", { name: "Back" }));
    fireEvent.click(await screen.findByRole("button", { name: /^(Leave without saving|Leave page)/ }));
    await screen.findByRole("heading", { name: "Destination" });
    expect(posts()).toHaveLength(0);
    expect(localStorage.length).toBe(0);
    expect(sessionStorage.length).toBe(0);
});
it("does not warn or lose the draft on same-finding panel changes", async () => {
    const router = setup();
    await draft();
    for (const name of ["Evidence", "History", "Assessment"]) {
        fireEvent.click(screen.getByRole("tab", { name }));
        expect(screen.queryByRole("dialog")).toBeNull();
        expect(router.state.location.pathname).toBe("/findings/finding-1");
    }
    expect(screen.getByLabelText("Review reason")).toHaveValue("Private investigation draft");
    expect(posts()).toHaveLength(0);
});
it("recognises reverting the draft as clean", async () => {
    setup();
    await draft();
    fireEvent.change(screen.getByLabelText("Human review label"), { target: { value: "" } });
    fireEvent.change(screen.getByLabelText("Review author"), { target: { value: "" } });
    fireEvent.change(screen.getByLabelText("Review reason"), { target: { value: "" } });
    expect(unload()).toBe(false);
    fireEvent.click(screen.getByRole("link", { name: "Back" }));
    await screen.findByRole("heading", { name: "Destination" });
});
it("allows departure after a confirmed save despite the retained reviewer name", async () => {
    post = async (init) => {
        const input = JSON.parse(String(init.body));
        rows = [{ ...reviewFixture, ...input, revision: 1 }];
        return Response.json(rows[0], { status: 201 });
    };
    setup();
    await draft();
    fireEvent.click(screen.getByRole("button", { name: "Save human review" }));
    await screen.findByText("Human review saved as revision 1.");
    expect(screen.getByLabelText("Review author")).toHaveValue("Synthetic reviewer");
    expect(screen.getByLabelText("Review reason")).toHaveValue("");
    expect(unload()).toBe(false);
    fireEvent.click(screen.getByRole("link", { name: "Back" }));
    await screen.findByRole("heading", { name: "Destination" });
    expect(posts()).toHaveLength(1);
});
it("retains draft and conflict acknowledgement without auto-resubmission", async () => {
    post = async () => {
        rows = [{ ...reviewFixture, revision: 3 }];
        return Response.json(
            { error: "REVIEW_CONFLICT", message: "Review changed", request_id: "synthetic" },
            { status: 409 },
        );
    };
    setup();
    await draft();
    fireEvent.click(screen.getByRole("button", { name: "Save human review" }));
    const acknowledge = await screen.findByRole("button", { name: "Use latest review revision (3)" });
    await waitFor(() => expect(acknowledge).toBeEnabled());
    fireEvent.click(acknowledge);
    expect(screen.getByLabelText("Review reason")).toHaveValue("Private investigation draft");
    expect(unload()).toBe(true);
    fireEvent.click(screen.getByRole("link", { name: "Back" }));
    fireEvent.click(await screen.findByRole("button", { name: "Stay" }));
    expect(posts()).toHaveLength(1);
});
it("does not abort or duplicate an in-flight save while preserving panel switches", async () => {
    let finish!: (response: Response) => void;
    post = () =>
        new Promise<Response>((resolve) => {
            finish = resolve;
        });
    setup();
    await draft();
    fireEvent.click(screen.getByRole("button", { name: "Save human review" }));
    await waitFor(() => expect(posts()).toHaveLength(1));
    fireEvent.click(screen.getByRole("tab", { name: "Evidence" }));
    fireEvent.click(screen.getByRole("tab", { name: "Assessment" }));
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(screen.getByRole("button", { name: "Save human review" })).toBeDisabled();
    fireEvent.click(screen.getByRole("link", { name: "Back" }));
    fireEvent.click(await screen.findByRole("button", { name: "Stay" }));
    expect(posts()).toHaveLength(1);
    rows = [
        {
            ...reviewFixture,
            label: "unknown",
            reviewer: "Synthetic reviewer",
            reason: "Private investigation draft",
            revision: 1,
        },
    ];
    await act(async () => finish(Response.json(rows[0], { status: 201 })));
    await screen.findByText("Human review saved as revision 1.");
    expect(unload()).toBe(false);
    expect(posts()).toHaveLength(1);
});

it("keeps the departure warning accessible even when the dirty review panel is hidden", async () => {
    setup();
    await draft();
    fireEvent.click(screen.getByRole("tab", { name: "Evidence" }));
    expect(screen.queryByRole("dialog")).toBeNull();
    fireEvent.click(screen.getByRole("link", { name: "Back" }));
    const dialog = await screen.findByRole("dialog", { name: "Leave this form?" });
    expect(dialog).toBeVisible();
    fireEvent.click(screen.getByRole("button", { name: "Stay" }));
    fireEvent.click(screen.getByRole("tab", { name: "Assessment" }));
    expect(screen.getByLabelText("Review reason")).toHaveValue("Private investigation draft");
});

it("keeps an explicit departure choice truthful after the pending save is confirmed", async () => {
    let finish!: (response: Response) => void;
    post = () =>
        new Promise<Response>((resolve) => {
            finish = resolve;
        });
    setup();
    await draft();
    fireEvent.click(screen.getByRole("button", { name: "Save human review" }));
    await waitFor(() => expect(posts()).toHaveLength(1));
    fireEvent.click(screen.getByRole("link", { name: "Back" }));
    await screen.findByRole("dialog", { name: "Leave this form?" });
    rows = [
        {
            ...reviewFixture,
            label: "unknown",
            reviewer: "Synthetic reviewer",
            reason: "Private investigation draft",
            revision: 1,
        },
    ];
    await act(async () => finish(Response.json(rows[0], { status: 201 })));
    await screen.findByText("Human review saved as revision 1.");
    expect(unload()).toBe(false);
    expect(screen.getByRole("dialog", { name: "Leave this form?" })).toBeVisible();
    expect(screen.getByText(/A save request that has already been sent will not be canceled/)).toBeVisible();
    expect(screen.queryByRole("button", { name: "Leave without saving" })).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Leave page" }));
    await screen.findByRole("heading", { name: "Destination" });
    expect(posts()).toHaveLength(1);
});
it("keeps an unacknowledged save protected without automatic retry", async () => {
    post = async () => {
        throw new TypeError("Synthetic lost response");
    };
    setup();
    await draft();
    fireEvent.click(screen.getByRole("button", { name: "Save human review" }));
    await screen.findByRole("alert");
    expect(screen.getByLabelText("Review reason")).toHaveValue("Private investigation draft");
    expect(unload()).toBe(true);
    fireEvent.click(screen.getByRole("link", { name: "Back" }));
    fireEvent.click(await screen.findByRole("button", { name: "Stay" }));
    expect(posts()).toHaveLength(1);
    expect(JSON.parse(String(posts()[0]![1]?.body))).toMatchObject({
        expected_revision: 0,
        reason: "Private investigation draft",
    });
});
it("protects browser Back and allows explicitly discarding the draft", async () => {
    const router = setup();
    await draft();
    await act(async () => router.navigate("/findings/finding-2#review"));
    fireEvent.click(await screen.findByRole("button", { name: "Stay" }));
    expect(router.state.location.pathname).toBe("/findings/finding-1");
    await act(async () => router.navigate("/findings/finding-2#review"));
    fireEvent.click(await screen.findByRole("button", { name: /^(Leave without saving|Leave page)/ }));
    await screen.findByText(/No human review recorded/);
    expect(router.state.location.pathname).toBe("/findings/finding-2");
    expect(screen.getByLabelText("Review reason")).toHaveValue("");
    expect(unload()).toBe(false);
    await act(async () => router.navigate(-1));
    await draft();
    await act(async () => router.navigate(1));
    await screen.findByRole("dialog", { name: "Leave this form?" });
    fireEvent.click(screen.getByRole("button", { name: "Stay" }));
    expect(screen.getByLabelText("Review reason")).toHaveValue("Private investigation draft");
});
it("does not let an old save clear the next finding draft after explicit departure", async () => {
    let finish!: (response: Response) => void;
    post = () =>
        new Promise<Response>((resolve) => {
            finish = resolve;
        });
    const router = setup();
    await draft();
    fireEvent.click(screen.getByRole("button", { name: "Save human review" }));
    await waitFor(() => expect(posts()).toHaveLength(1));
    await act(async () => router.navigate("/findings/finding-2#review"));
    fireEvent.click(await screen.findByRole("button", { name: /^(Leave without saving|Leave page)/ }));
    await draft();
    fireEvent.change(screen.getByLabelText("Review reason"), { target: { value: "New finding private draft" } });
    await act(async () =>
        finish(
            Response.json(
                {
                    ...reviewFixture,
                    label: "unknown",
                    reviewer: "Synthetic reviewer",
                    reason: "Private investigation draft",
                    revision: 1,
                },
                { status: 201 },
            ),
        ),
    );
    expect(screen.getByLabelText("Review reason")).toHaveValue("New finding private draft");
    expect(unload()).toBe(true);
    expect(posts()).toHaveLength(1);
});
it("protects invalid drafts even when they cannot be submitted", async () => {
    setup();
    await draft();
    fireEvent.change(screen.getByLabelText("Review reason"), { target: { value: "x".repeat(2049) } });
    expect(screen.getByRole("button", { name: "Save human review" })).toBeDisabled();
    expect(unload()).toBe(true);
    fireEvent.click(screen.getByRole("link", { name: "Back" }));
    await screen.findByRole("dialog", { name: "Leave this form?" });
    expect(posts()).toHaveLength(0);
});
