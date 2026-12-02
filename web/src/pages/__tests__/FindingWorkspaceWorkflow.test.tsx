import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { useQueryClient, type QueryClient } from "@tanstack/react-query";
import { Route, Routes, useLocation, useNavigate } from "react-router-dom";
import { act, fireEvent, render, screen, waitFor } from "@/test/test-utils";
import FindingDetailPage from "../FindingDetailPage";
import { findingFixture, evidenceFixture } from "@/test/finding-fixtures";
import { attemptFixture, reviewFixture } from "@/test/assessment-fixtures";
import { assessmentKeys } from "@/hooks/assessment";

const fetcher = vi.fn(), reply = (data: unknown, status = 200) => new Response(status === 204 ? null : JSON.stringify(data), { status });
const posts = () => fetcher.mock.calls.filter(([, init]) => init?.method === "POST");
let client: QueryClient, artifactID: string | undefined, artifactSignal: AbortSignal | undefined;
let reviews: typeof reviewFixture[];
let write: (init: RequestInit) => Promise<Response>;
function Navigation() {
    client = useQueryClient(); const location = useLocation(), navigate = useNavigate();
    return <><output aria-label="Finding URL">{location.search}{location.hash}</output>
        <button onClick={() => navigate({ pathname: location.pathname, search: location.search, hash: location.hash }, { replace: true, state: { from: "/campaigns/source?tab=runs#saved" } })}>Set return link</button></>;
}
function show(query = "") {
    return render(<><Navigation /><Routes><Route path="findings/:id" element={<FindingDetailPage />} /></Routes></>, { initialEntries: [`/ui/findings/finding-1${query}`] });
}
beforeEach(() => {
    reviews = []; artifactID = undefined; artifactSignal = undefined;
    write = async () => { throw new Error("Unexpected submission"); };
    fetcher.mockReset().mockImplementation(async (raw: string, init: RequestInit) => {
        const path = new URL(raw, "https://local.test").pathname;
        if (init.method === "POST") return write(init);
        if (path === "/api/v1/findings/finding-1") return reply({ ...findingFixture, artifact_id: artifactID });
        if (path.endsWith("/evidence")) return reply(evidenceFixture);
        if (path.endsWith("/artifact")) {
            artifactSignal = init.signal as AbortSignal;
            return new Promise<Response>((_resolve, reject) => artifactSignal!.addEventListener("abort", () => reject(new DOMException("Aborted", "AbortError"))));
        }
        if (path.endsWith("/reviews")) return reply(reviews);
        if (path.endsWith("/analyses")) return reply([attemptFixture]);
        if (path.endsWith(`/analyses/${attemptFixture.id}`)) return reply({ ...attemptFixture, input: { schema_version: attemptFixture.evidence_schema_version, finding_id: "finding-1", marker: "SAVED_INPUT_PREVIEW" } });
        return reply(undefined, 204);
    }); vi.stubGlobal("fetch", fetcher);
});
afterEach(() => vi.unstubAllGlobals());

describe("finding workspace state and read lifetimes", () => {
    it("opens review anchors without hidden evidence reads and preserves return navigation", async () => {
        show("?tag=one&tag=two#review");
        await screen.findByLabelText("Review reason");
        expect(screen.getByRole("tab", { name: "Assessment" })).toHaveAttribute("aria-selected", "true");
        expect(fetcher.mock.calls.some(([url]) => /\/(evidence|artifact)$/.test(url))).toBe(false);
        fireEvent.click(screen.getByRole("tab", { name: "Evidence" }));
        expect(screen.getByLabelText("Finding URL")).toHaveTextContent("?tag=one&tag=two&tab=evidence#review");
        fireEvent.click(screen.getByRole("button", { name: "Set return link" }));
        fireEvent.click(screen.getByRole("tab", { name: "History" }));
        expect(screen.getByRole("link", { name: "Back" })).toHaveAttribute("href", "/ui/campaigns/source?tab=runs#saved");
        expect(posts()).toHaveLength(0);
    });

    it("keeps an in-flight human review and its exact revision across tabs", async () => {
        let finish!: (response: Response) => void;
        write = () => new Promise<Response>(resolve => { finish = resolve; });
        show("#review"); await screen.findByText(/No human review recorded/);
        fireEvent.change(screen.getByLabelText("Human review label"), { target: { value: "unknown" } });
        fireEvent.change(screen.getByLabelText("Review author"), { target: { value: "Reviewer" } });
        fireEvent.change(screen.getByLabelText("Review reason"), { target: { value: "Retained draft" } });
        fireEvent.click(screen.getByRole("button", { name: "Save human review" }));
        await waitFor(() => expect(posts()).toHaveLength(1));
        expect(JSON.parse(posts()[0]![1].body)).toMatchObject({ expected_revision: 0, reason: "Retained draft" });
        fireEvent.click(screen.getByRole("tab", { name: "Evidence" })); fireEvent.click(screen.getByRole("tab", { name: "Assessment" }));
        expect(screen.getByLabelText("Review reason")).toHaveValue("Retained draft");
        expect(screen.getByRole("button", { name: "Save human review" })).toBeDisabled();
        expect(posts()).toHaveLength(1);
        reviews = [{ ...reviewFixture, label: "unknown", reviewer: "Reviewer", reason: "Retained draft", revision: 1 }];
        await act(async () => finish(reply(reviews[0], 201)));
        await screen.findByText("Human review saved as revision 1.");
        expect(posts()).toHaveLength(1); expect(screen.getByText("UNCONFIRMED")).toBeInTheDocument();
    });

    it("cancels an artifact read when leaving Evidence", async () => {
        artifactID = "artifact-1"; show("#artifact");
        await waitFor(() => expect(artifactSignal).toBeDefined());
        fireEvent.click(screen.getByRole("tab", { name: "History" }));
        expect(artifactSignal!.aborted).toBe(true);
        expect(screen.queryByRole("heading", { name: "Artifact preview" })).not.toBeInTheDocument();
        expect(posts()).toHaveLength(0);
    });

    it("releases saved analysis input on navigation while retaining the selected receipt", async () => {
        show(`?analysis_id=${attemptFixture.id}`);
        fireEvent.click(await screen.findByRole("button", { name: "View saved input" }));
        await waitFor(() => expect(screen.getByRole("button", { name: "Download saved input (JSON)" })).toBeEnabled());
        expect(client.getQueryData(assessmentKeys.analysisInput("finding-1", attemptFixture.id))).toBeDefined();
        fireEvent.click(screen.getByRole("tab", { name: "Evidence" }));
        await waitFor(() => expect(client.getQueryData(assessmentKeys.analysisInput("finding-1", attemptFixture.id))).toBeUndefined());
        const reads = fetcher.mock.calls.length;
        fireEvent.click(screen.getByRole("tab", { name: "Assessment" }));
        await screen.findByRole("button", { name: "View saved input" });
        expect(screen.queryByRole("button", { name: "Download saved input (JSON)" })).not.toBeInTheDocument();
        expect(client.getQueryData(assessmentKeys.analysisInput("finding-1", attemptFixture.id))).toBeUndefined();
        await waitFor(() => expect(fetcher.mock.calls.slice(reads).filter(([url]) => url.endsWith(`/analyses/${attemptFixture.id}`))).toHaveLength(1));
        for (const tab of screen.getAllByRole("tab")) expect(document.getElementById(tab.getAttribute("aria-controls")!)).toHaveAttribute("role", "tabpanel");
        expect(posts()).toHaveLength(0);
    });
});
