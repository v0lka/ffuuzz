import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { Route, Routes } from "react-router-dom";
import { render, screen, fireEvent, waitFor, within } from "@/test/test-utils";
import FindingDetailPage from "@/pages/FindingDetailPage";
import FindingsPage from "@/pages/FindingsPage";
import { mlCapabilities, mlFinding } from "@/test/ml-fixtures";
import { evidenceFixture } from "@/test/finding-fixtures";

const fetcher = vi.fn(); let reproduced = false, ready = false;
const reply = (value: unknown, status = 200) => ({ ok: status < 400, status, json: async () => value });
beforeEach(() => {
    reproduced = false; ready = false;
    fetcher.mockReset().mockImplementation(async (url: string, init: RequestInit = {}) => {
        if (url.endsWith("/reproduce")) { reproduced = true; return reply({ finding_id: mlFinding.id, reproduce_status: "ENQUEUED", runs: 3 }, 202); }
        if (url.endsWith("/ml/capabilities")) return ready ? reply(mlCapabilities) : reply({ error: "ML_UNAVAILABLE", message: "Unavailable", request_id: "test" }, 503);
        if (url.endsWith("/evidence")) return reply({ ...evidenceFixture, finding_type: mlFinding.type });
        if (url.includes("/analyses?")) return reply(undefined, 204);
        if (url === "/api/v1/findings/finding-1") return reply({ ...mlFinding, details: { ...mlFinding.details, raw_body: "PRIVATE_BODY", vector: ["PRIVATE_VECTOR"] }, reproduce_status: reproduced ? "CONFIRMED" : undefined });
        if (url.includes("/findings?")) return reply([mlFinding, { ...mlFinding, id: "embedding-1", type: "EMBEDDING_ANOMALY" }]);
        if (url.includes("/campaigns?")) return reply(undefined, 204);
        throw new Error(`Unexpected request: ${url} ${init.method}`);
    });
    vi.stubGlobal("fetch", fetcher);
});
afterEach(() => vi.unstubAllGlobals());

describe("ML finding workflows", () => {
    it("permits reproduction from the list when the matching detector is ready", async () => {
        ready = true;
        render(<FindingsPage />, { initialEntries: ["/ui/findings"] });
        fireEvent.click(await screen.findByRole("button", { name: "Actions for finding finding-1" }));
        const dialog = await screen.findByRole("dialog", { name: "Finding actions" });
        fireEvent.click(await within(dialog).findByRole("button", { name: "Reproduce" }));
        await waitFor(() => expect(reproduced).toBe(true));
    });
    it("keeps INFO/UNCONFIRMED and safe provenance when reproduction confirms an observation", async () => {
        reproduced = true;
        render(<Routes><Route path="findings/:id" element={<FindingDetailPage />} /></Routes>, { initialEntries: ["/ui/findings/finding-1"] });
        const evidence = await screen.findByRole("region", { name: "ML finding evidence" }); expect(evidence).toHaveTextContent("Anomaly score: 0.83"); expect(screen.getByText("Formal severity: INFO")).toBeInTheDocument(); expect(document.body).not.toHaveTextContent("PRIVATE_");
        expect(fetcher.mock.calls.every(([, init]) => init.method === "GET")).toBe(true);
        expect(screen.queryByRole("button", { name: "Reproduce (3 runs)" })).toBeNull(); expect(screen.getByLabelText("Reproduction status")).toHaveTextContent("Observation reproduced (CONFIRMED)");
        expect(screen.getByText("UNCONFIRMED")).toBeInTheDocument(); expect(screen.getByText(/It does not confirm a vulnerability/)).toBeInTheDocument(); expect(screen.getByText("Formal severity: INFO")).toBeInTheDocument();
        expect(fetcher.mock.calls.filter(([, init]) => init.method === "POST").map(([url]) => url)).toEqual([]);
    });
    it("offers both ML filters and explains observation reproduction in quick actions", async () => {
        render(<FindingsPage />, { initialEntries: ["/ui/findings"] });
        const endpoints = await screen.findAllByRole("link", { name: `${mlFinding.method} ${mlFinding.endpoint}` });
        expect(endpoints.some(endpoint => endpoint.getAttribute("href") === `/ui/findings/${mlFinding.id}`)).toBe(true);
        expect(screen.getByText("ISOLATION FOREST")).toBeInTheDocument();
        const filter = screen.getByLabelText("Filter findings by type"); expect(within(filter).getByRole("option", { name: "ISOLATION FOREST ANOMALY" })).toHaveValue("ISOLATION_FOREST_ANOMALY");
        fireEvent.change(filter, { target: { value: "EMBEDDING_ANOMALY" } }); await waitFor(() => expect(fetcher.mock.calls.some(([url]) => String(url).includes("type=EMBEDDING_ANOMALY"))).toBe(true));
        expect(await screen.findByText(/For ML findings, reproduction CONFIRMED/)).toBeInTheDocument(); fireEvent.keyDown(window, { key: "j" }); fireEvent.keyDown(window, { key: "r" }); fireEvent.click(screen.getByRole("button", { name: "Actions for finding finding-1" }));
        const dialog = await screen.findByRole("dialog", { name: "Finding actions" }); expect(within(dialog).getByText(/It does not confirm a vulnerability/)).toBeInTheDocument(); expect(within(dialog).queryByRole("button", { name: "Reproduce" })).toBeNull(); expect(fetcher.mock.calls.every(([, init]) => init.method === "GET")).toBe(true);
    });
});
