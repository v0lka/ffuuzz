import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { fireEvent, render, screen, waitFor, within } from "@/test/test-utils";
import { FindingReview } from "@/components/FindingReview";
import { CampaignDataset } from "@/components/CampaignDataset";
import { datasetFixture, reviewFixture } from "@/test/assessment-fixtures";
import { downloadBlob } from "@/utils/download";
import type { FindingReview as Review, ReviewInput } from "@/types/assessment";

vi.mock("@/utils/download", () => ({ downloadBlob: vi.fn() }));
let rows: Review[], conflict: boolean;
const writes: ReviewInput[] = [];
const fetcher = vi.fn();
const response = (value: unknown, status = 200) => ({ ok: status < 400, status, json: async () => value });
const show = () => render(<FindingReview findingId="finding-1" campaignId="campaign-1" initiallyOpen />, { initialEntries: ["/ui"] });
async function draft(label = "true_positive") {
    await screen.findByText(/Saved human label:/);
    fireEvent.change(screen.getByLabelText("Human review label"), { target: { value: label } });
    fireEvent.change(screen.getByLabelText("Review author"), { target: { value: "Human reviewer" } });
}
const save = () => fireEvent.click(screen.getByRole("button", { name: "Save human review" }));
const blobText = (blob: Blob) => new Promise<string>((resolve, reject) => {
    const reader = new FileReader(); reader.onload = () => resolve(String(reader.result)); reader.onerror = reject; reader.readAsText(blob);
});

beforeEach(() => {
    rows = []; conflict = false; writes.length = 0; vi.mocked(downloadBlob).mockReset();
    fetcher.mockReset().mockImplementation(async (raw: string, init?: RequestInit) => {
        if (raw.includes("/reviews")) {
            if (init?.method === "POST") {
                const input = JSON.parse(String(init.body)) as ReviewInput; writes.push(input);
                if (conflict) {
                    conflict = false;
                    rows = [{ ...reviewFixture, id: "concurrent-review", revision: 3, priority: 3 }, ...rows];
                    return response({ error: "REVIEW_CONFLICT", message: "Review changed", request_id: "priority-conflict" }, 409);
                }
                const saved = { ...reviewFixture, ...input, id: `review-${input.expected_revision + 1}`, revision: input.expected_revision + 1 };
                rows = [saved, ...rows]; return response(saved, 201);
            }
            return response(rows, rows.length ? 200 : 204);
        }
        if (raw.includes("/dataset")) return response([
            { ...datasetFixture, priority: 0, private_note: "PRIVATE_NOTE" },
            { ...datasetFixture, finding_id: "unlabeled-priority", priority: undefined, private_note: "PRIVATE_NOTE" },
        ]);
        throw new Error(`Unexpected request: ${raw}`);
    });
    vi.stubGlobal("fetch", fetcher);
});
afterEach(() => vi.unstubAllGlobals());

describe("Explicit human review priority", () => {
    it.each([0, 1, 2, 3])("saves explicit priority %s without changing the label or revision contract", async priority => {
        show(); await draft("false_positive");
        expect(screen.getByLabelText("Human review priority")).toHaveValue("");
        fireEvent.change(screen.getByLabelText("Human review priority"), { target: { value: String(priority) } });
        save(); save(); await screen.findByText("Human review saved as revision 1.");
        expect(writes).toEqual([{ label: "false_positive", priority, reviewer: "Human reviewer", reason: "", expected_revision: 0 }]);
        expect(screen.getByRole("table", { name: "Human review history" })).toHaveTextContent(`Human priority: ${priority}`);
        expect(screen.getByLabelText("Human review priority")).toHaveValue("");
        expect(screen.getByText(/not severity or exploitability/)).toBeInTheDocument();
    });

    it("clears a prior priority by appending an unlabeled revision while keeping the older review", async () => {
        rows = [{ ...reviewFixture, priority: 3 }]; show(); await draft();
        expect(screen.getByLabelText("Human review priority")).toHaveValue("");
        save(); await screen.findByText("Human review saved as revision 2.");
        expect(writes[0]).toEqual({ label: "true_positive", reviewer: "Human reviewer", reason: "", expected_revision: 1 });
        await waitFor(() => expect(screen.getByText(/Saved human review priority:/)).toHaveTextContent("Not labeled"));
        const history = screen.getByRole("table", { name: "Human review history" });
        expect(history).toHaveTextContent("Human priority: 3 — Highest"); expect(history).toHaveTextContent("Human priority: Not labeled");
    });

    it("clears and disables priority for unknown and never sends an unknown-priority pair", async () => {
        show(); await draft();
        fireEvent.change(screen.getByLabelText("Human review priority"), { target: { value: "0" } });
        fireEvent.change(screen.getByLabelText("Human review label"), { target: { value: "unknown" } });
        expect(screen.getByLabelText("Human review priority")).toBeDisabled(); expect(screen.getByLabelText("Human review priority")).toHaveValue("");
        fireEvent.change(screen.getByLabelText("Human review label"), { target: { value: "false_positive" } });
        expect(screen.getByLabelText("Human review priority")).toBeEnabled(); expect(screen.getByLabelText("Human review priority")).toHaveValue("");
        fireEvent.change(screen.getByLabelText("Human review label"), { target: { value: "unknown" } });
        save(); await screen.findByText("Human review saved as revision 1.");
        expect(writes[0]).toEqual({ label: "unknown", reviewer: "Human reviewer", reason: "", expected_revision: 0 });
    });

    it("retains priority zero across a revision conflict and requires explicit acknowledgement", async () => {
        rows = [reviewFixture]; conflict = true; show(); await draft();
        fireEvent.change(screen.getByLabelText("Human review priority"), { target: { value: "0" } });
        save(); expect(await screen.findByRole("alert")).toHaveTextContent("priority-conflict");
        const acknowledge = await screen.findByRole("button", { name: "Use latest review revision (3)" });
        await waitFor(() => expect(acknowledge).toBeEnabled());
        expect(screen.getByLabelText("Human review priority")).toHaveValue("0"); expect(screen.getByRole("button", { name: "Save human review" })).toBeDisabled();
        expect(writes).toHaveLength(1); fireEvent.click(acknowledge); save(); await screen.findByText("Human review saved as revision 4.");
        expect(writes.map(row => ({ priority: row.priority, expected_revision: row.expected_revision }))).toEqual([{ priority: 0, expected_revision: 1 }, { priority: 0, expected_revision: 3 }]);
    });

    it("distinguishes zero from absent priority in dataset display and page downloads", async () => {
        render(<CampaignDataset campaignId="campaign-1" />, { initialEntries: ["/ui"] });
        const table = await screen.findByRole("table", { name: "Labeled dataset examples" });
        expect(within(table).getByText("0 — Lowest")).toBeInTheDocument(); expect(within(table).getByText("Not labeled")).toBeInTheDocument();
        fireEvent.click(screen.getByRole("button", { name: "Download dataset page (JSON)" }));
        const [blob] = vi.mocked(downloadBlob).mock.calls[0]!; const output = await blobText(blob);
        const exported = JSON.parse(output); expect(exported[0].priority).toBe(0); expect(exported[1]).not.toHaveProperty("priority");
        expect(output).not.toContain("PRIVATE_NOTE"); expect(output).not.toContain("private_note");
    });
});
