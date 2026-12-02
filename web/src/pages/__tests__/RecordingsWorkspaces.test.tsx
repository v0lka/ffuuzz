import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { Link } from "react-router-dom";
import { fireEvent, render, screen, waitFor, within } from "@/test/test-utils";
import RecordingsPage from "../RecordingsPage";
import { emptyCaptureFixture } from "@/test/capture-fixtures";
import { browserSessionFixture } from "@/test/browser-capture-fixtures";

const fetcher = vi.fn();
const result = { imported: 1, skipped: 0, failed: 0, total: 1, session_ids: ["new-recording"], skipped_session_ids: [], filtered: 0 };
beforeEach(() => {
    fetcher.mockReset().mockImplementation(async (raw: string, init?: RequestInit) => {
        const url = new URL(raw, "https://local.test");
        if (url.pathname.endsWith("/import/har") && init?.method === "POST") return Response.json(result, { status: 201 });
        if (url.pathname.endsWith("/capture-status")) return Response.json(emptyCaptureFixture);
        if (url.pathname.endsWith("/tree/page")) return Response.json({ items: [], counts_scope: "page" });
        if (url.pathname.endsWith("/availability")) return Response.json({ available: true, code: "AVAILABLE" });
        if (url.pathname.endsWith("/browser-capture/sessions")) return Response.json({ items: [], offset: 0, limit: 10, has_more: false });
        return Response.json([]);
    });
    vi.stubGlobal("fetch", fetcher);
});
afterEach(() => { vi.unstubAllGlobals(); });

function show(capture: string) {
    render(<><nav aria-label="Test modes">
        <Link to="/recordings?capture=import">Import mode</Link>
        <Link to="/recordings?capture=browser">Browser mode</Link>
        <Link to="/recordings?capture=proxy">Proxy mode</Link>
        <Link to="/recordings">Library</Link>
    </nav><RecordingsPage /></>, { initialEntries: [`/ui/recordings?capture=${capture}`] });
}

it("opens an inline import workspace, retains its file and options between modes, and imports only on submit", async () => {
    show("import");
    expect(screen.getByRole("heading", { name: "Import" })).toBeVisible();
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(screen.queryByRole("region", { name: "Test browser" })).toBeNull();
    expect(screen.queryByRole("region", { name: "Saved HTTP recordings" })).toBeNull();
    const file = new File(['{"log":{"version":"1.2","entries":[{}]}}'], "checkout.har");
    fireEvent.change(screen.getByLabelText("HAR, OpenAPI / Swagger, or FFUUZZ file"), { target: { files: [file] } });
    const patterns = await screen.findByLabelText("Exclude patterns");
    fireEvent.change(patterns, { target: { value: "*/health" } });
    fireEvent.click(screen.getByRole("link", { name: "Proxy mode" }));
    expect(await screen.findByRole("region", { name: "Main proxy capture" })).toBeVisible();
    expect(patterns).not.toBeVisible();
    fireEvent.click(screen.getByRole("link", { name: "Import mode" }));
    expect(patterns).toBeVisible();
    expect(patterns).toHaveValue("*/health");
    expect(screen.getByText("checkout.har")).toBeVisible();
    expect(fetcher.mock.calls.every(([, init]) => init?.method === "GET")).toBe(true);
    fireEvent.click(screen.getByRole("button", { name: "Import" }));
    await screen.findByText("Import complete");
    const submissions = fetcher.mock.calls.filter(([, init]) => init?.method === "POST");
    expect(submissions).toHaveLength(1);
    expect(submissions[0]![1].body.get("exclude_patterns")).toBe("*/health");
    expect(submissions[0]![1].body.get("file").name).toBe("checkout.har");
    const next = within(screen.getByRole("complementary", { name: "After traffic capture" }));
    expect(next.getByRole("link")).toHaveAttribute("href", "/ui/recordings");
});

it("retains the browser draft when changing collection modes without starting Chrome or a check", async () => {
    show("browser");
    const target = screen.getByLabelText("Test browser target URL");
    const origins = screen.getByLabelText("Test browser allowed origins");
    fireEvent.change(target, { target: { value: "https://shop.example.test/checkout" } });
    fireEvent.change(origins, { target: { value: "https://shop.example.test" } });
    fireEvent.click(screen.getByRole("link", { name: "Import mode" }));
    expect(target).not.toBeVisible();
    fireEvent.click(screen.getByRole("link", { name: "Browser mode" }));
    expect(target).toBeVisible();
    expect(target).toHaveValue("https://shop.example.test/checkout");
    expect(origins).toHaveValue("https://shop.example.test");
    await waitFor(() => expect(screen.getByRole("button", { name: "Open browser and start recording" })).toBeEnabled());
    expect(fetcher.mock.calls.every(([, init]) => init?.method === "GET")).toBe(true);
    fireEvent.click(screen.getByRole("link", { name: "Library" }));
    expect(screen.getByRole("heading", { name: "Saved requests" })).toBeVisible();
    const choices = within(screen.getByLabelText("Choose a testing method"));
    expect(choices.getByRole("link", { name: /Autopilot/ })).toHaveAttribute("href", "/ui/autopilot");
    expect(choices.getByRole("link", { name: /Set up a campaign/ })).toHaveAttribute("href", "/ui/campaigns/new");
});

it("lets the user open the library while an existing browser session is running", async () => {
    const session = browserSessionFixture();
    const otherwise = fetcher.getMockImplementation()!;
    fetcher.mockImplementation((raw: string, init?: RequestInit) => {
        const url = new URL(raw, "https://local.test");
        if (url.pathname.endsWith(`/sessions/${session.id}`)) return Promise.resolve(Response.json(session));
        if (url.pathname.endsWith(`/sessions/${session.id}/recordings`)) return Promise.resolve(Response.json({ items: [], limit: 10, offset: 0, has_more: false }));
        if (url.pathname.endsWith("/browser-capture/sessions")) return Promise.resolve(Response.json({ items: [session], limit: 10, offset: 0, has_more: false }));
        return otherwise(raw, init);
    });
    show("browser");
    await screen.findByRole("region", { name: "Selected browser session" });
    fireEvent.click(screen.getByRole("link", { name: "Library" }));
    await waitFor(() => expect(screen.getByRole("heading", { name: "Saved requests" })).toBeVisible());
    expect(screen.queryByRole("region", { name: "Selected browser session" })).toBeNull();
    expect(fetcher.mock.calls.every(([, init]) => init?.method === "GET")).toBe(true);
});
