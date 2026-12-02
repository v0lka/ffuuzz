import { beforeEach, afterEach, describe, it, expect, vi } from "vitest";
import { Routes, Route } from "react-router-dom";
import { render, screen, fireEvent, waitFor, within } from "@/test/test-utils";
import { FindingsTable } from "@/components/FindingsTable";
import FindingsPage from "@/pages/FindingsPage";
import { findingFixture } from "@/test/finding-fixtures";
import { requireAPIToken, setAPIToken } from "@/api/access";
const fetcher = vi.fn(), clipboard = vi.fn();
let reproduceFails = false, exportFails = false;
beforeEach(() => {
    reproduceFails = false; exportFails = false; clipboard.mockReset().mockResolvedValue(undefined);
    Object.defineProperty(navigator, "clipboard", { configurable: true, value: { writeText: clipboard } });
    vi.spyOn(URL, "createObjectURL").mockReturnValue("blob:artifact"); vi.spyOn(URL, "revokeObjectURL").mockImplementation(() => undefined); vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(() => undefined);
    fetcher.mockReset().mockImplementation(async (url: string) => {
        let value: unknown = {};
        if (url.endsWith("/reproduce")) return { ok: !reproduceFails, status: reproduceFails ? 409 : 202, json: async () => reproduceFails ? { error: "REPRODUCE_FAILED", message: "unavailable", request_id: "reproduce-request" } : { finding_id: findingFixture.id, reproduce_status: "ENQUEUED", runs: 3, enqueued_at: "2026-10-19T12:00:00Z" } };
        if (url.endsWith("/curl")) value = { request_id: "request-1", command: "curl https://local.test", shell: "sh" };
        if (url.endsWith("/artifact")) return new Response(JSON.stringify(exportFails ? { error: "ARTIFACT_UNAVAILABLE", message: "not published", request_id: "artifact-request" } : { finding_id: findingFixture.id, session: { entries: [] } }), { status: exportFails ? 422 : 200 });
        if (url.includes("/findings?")) value = [findingFixture];
        if (url.includes("/campaigns?")) value = [];
        return { ok: true, status: 200, json: async () => value };
    }); vi.stubGlobal("fetch", fetcher);
});
afterEach(() => { setAPIToken(""); vi.restoreAllMocks(); vi.unstubAllGlobals(); });
function show() { return render(<Routes><Route path="/" element={<FindingsTable findings={[findingFixture, { ...findingFixture, id: "finding-2" }]} />} /><Route path="/findings/:id" element={<h1>Finding destination</h1>} /></Routes>, { initialEntries: ["/ui"] }); }
describe("Finding quick actions and keyboard", () => {
    it("selects rows with j/k, deduplicates r, and opens the selected finding with Enter", async () => {
        show(); fireEvent.keyDown(document.body, { key: "j" });
        expect(screen.getByRole("button", { name: "Actions for finding finding-1" }).closest("tr")).toHaveAttribute("aria-selected", "true");
        fireEvent.keyDown(document.body, { key: "j" }); fireEvent.keyDown(document.body, { key: "k" });
        fireEvent.keyDown(document.body, { key: "r" }); fireEvent.keyDown(document.body, { key: "r" });
        await screen.findByText(/Reproduction queued/);
        expect(fetcher.mock.calls.filter(([url]) => String(url).endsWith("/reproduce"))).toHaveLength(1);
        fireEvent.keyDown(document.body, { key: "Enter" }); await screen.findByText("Finding destination");
    });
    it("ignores input, textarea, contenteditable, modifiers, repeat and open dialogs", () => {
        const view = show();
        for (const tag of ["input", "textarea", "select", "div"]) {
            const element = document.createElement(tag); if (tag === "div") element.setAttribute("contenteditable", "true"); document.body.append(element);
            fireEvent.keyDown(element, { key: "j" }); fireEvent.keyDown(element, { key: "r" }); element.remove();
        }
        for (const options of [{ ctrlKey: true }, { metaKey: true }, { altKey: true }, { shiftKey: true }, { repeat: true }]) fireEvent.keyDown(document.body, { key: "j", ...options });
        const dialog = document.createElement("dialog"); dialog.open = true; document.body.append(dialog); fireEvent.keyDown(document.body, { key: "j" }); dialog.remove();
        expect(view.container.querySelector('[aria-selected="true"]')).toBeNull();
        expect(fetcher).not.toHaveBeenCalled();
    });
    it("provides accessible contextual actions, copies cURL and reports safe export failures", async () => {
        show(); fireEvent.click(screen.getByRole("button", { name: "Actions for finding finding-1" }));
        const dialog = await screen.findByRole("dialog", { name: "Finding actions" });
        expect(within(dialog).getByRole("link", { name: "View Artifact" })).toHaveAttribute("href", "/ui/findings/finding-1#artifact");
        fireEvent.click(within(dialog).getByRole("button", { name: "Copy cURL" })); await waitFor(() => expect(clipboard).toHaveBeenCalledWith("curl https://local.test"));
        exportFails = true; fireEvent.click(within(dialog).getByRole("button", { name: "Export" }));
        expect(await within(dialog).findByRole("alert")).toHaveTextContent("artifact-request");
        exportFails = false; fireEvent.click(within(dialog).getByRole("button", { name: "Export" })); await waitFor(() => expect(URL.createObjectURL).toHaveBeenCalled());
    });
    it("does not take keyboard focus when a finding dialog mounts after access is revoked", async () => {
        show();
        requireAPIToken();
        const token = document.createElement("input");
        document.body.append(token);
        token.focus();
        fireEvent.click(screen.getByRole("button", { name: "Actions for finding finding-1" }));
        await waitFor(() => expect(document.querySelector('dialog[aria-label="Finding actions"]')).not.toBeNull());
        expect(document.querySelector("dialog[open]")).toBeNull();
        expect(token).toHaveFocus();
        token.remove();
    });
    it("shows reproduction errors without silently discarding them", async () => {
        reproduceFails = true; show(); fireEvent.keyDown(document.body, { key: "j" }); fireEvent.keyDown(document.body, { key: "r" });
        expect(await screen.findByRole("alert")).toHaveTextContent("reproduce-request");
    });
    it("keeps reproduction failures inside the active modal and permits retry", async () => {
        reproduceFails = true; show(); fireEvent.click(screen.getByRole("button", { name: "Actions for finding finding-1" }));
        const dialog = await screen.findByRole("dialog", { name: "Finding actions" });
        fireEvent.click(within(dialog).getByRole("button", { name: "Reproduce" }));
        expect(await within(dialog).findByRole("alert")).toHaveTextContent("reproduce-request");
        reproduceFails = false; fireEvent.click(within(dialog).getByRole("button", { name: "Reproduce" }));
        await waitFor(() => expect(within(dialog).getByRole("button", { name: "Reproduction queued" })).toBeDisabled());
        expect(within(dialog).queryByRole("alert")).not.toBeInTheDocument();
    });
    it("focuses the campaign filter with f even when the table is not yet loaded", async () => {
        render(<FindingsPage />, { initialEntries: ["/ui/findings"] });
        await screen.findByLabelText("Filter findings by campaign"); fireEvent.keyDown(document.body, { key: "f" });
        expect(screen.getByLabelText("Filter findings by campaign")).toHaveFocus();
    });
});
