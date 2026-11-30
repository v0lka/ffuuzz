import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { fireEvent, render, screen, within } from "@/test/test-utils";
import { MLTriageModelDetails } from "@/components/MLTriageModel";
import { FindingFeatures } from "@/components/FindingFeatures";
import { FindingReview } from "@/components/FindingReview";
import { CampaignDataset } from "@/components/CampaignDataset";
import { triageCoverageFixture, triageModelFixture, triageV2ModelFixture } from "@/test/ml-triage-fixtures";
import { datasetFixture, featuresFixture, featuresV2Fixture, reviewFixture } from "@/test/assessment-fixtures";
import { downloadBlob } from "@/utils/download";

vi.mock("@/utils/download", () => ({ downloadBlob: vi.fn() }));
const fetcher = vi.fn(), reply = (data: unknown) => ({ ok: true, status: 200, json: async () => data });
const showModel = (model = triageV2ModelFixture) => render(<MLTriageModelDetails model={model} />, { initialEntries: ["/ui"] });
const text = (group: HTMLElement, label: string) => within(group).getByText(label, { exact: true }).parentElement!.querySelector("dd")!.textContent;
const readBlob = (blob: Blob) => new Promise<string>((resolve, reject) => { const reader = new FileReader(); reader.onload = () => resolve(String(reader.result)); reader.onerror = reject; reader.readAsText(blob); });
beforeEach(() => { fetcher.mockReset(); vi.stubGlobal("fetch", fetcher); vi.mocked(downloadBlob).mockReset(); });
afterEach(() => vi.unstubAllGlobals());

describe("Feature schema versions and saved coverage", () => {
    it("shows mixed source-schema counts and per-field shares using post-dedup split totals", () => {
        showModel(); expect(screen.getByText("v2", { exact: true })).toBeVisible(); fireEvent.click(screen.getByText("Feature coverage by split")); const table = screen.getByRole("table", { name: "ML model feature coverage" });
        expect(within(table).getByRole("row", { name: "Legacy examples (v1) 10 / 20 (50%) 20 / 20 (100%) 10 / 20 (50%)" })).toBeVisible();
        expect(within(table).getByRole("row", { name: "Current examples (v2) 10 / 20 (50%) 0 / 20 (0%) 10 / 20 (50%)" })).toBeVisible();
        expect(within(table).getByRole("row", { name: "Latency baseline correlation (Pearson r) 5 / 20 (25%) 0 / 20 (0%) 5 / 20 (25%)" })).toBeVisible();
        expect(within(table).getByRole("row", { name: "Body size baseline correlation (Pearson r) 0 / 20 (0%) 0 / 20 (0%) 0 / 20 (0%)" })).toBeVisible(); expect(screen.getByText(/Counts and shares describe examples after deduplication/)).toBeVisible(); expect(fetcher).not.toHaveBeenCalled();
    });
    it("keeps frozen v1 coverage unknown and does not create a zero-filled coverage table", () => {
        showModel(triageModelFixture); expect(screen.getByText("v1 (legacy)", { exact: true })).toBeVisible(); expect(screen.getByRole("region", { name: "Saved model feature coverage" })).toHaveTextContent("not recorded"); expect(screen.queryByRole("table", { name: "ML model feature coverage" })).not.toBeInTheDocument(); expect(fetcher).not.toHaveBeenCalled();
    });
    it("handles absent optional v2 coverage without breaking the saved model", () => {
        showModel({ ...triageV2ModelFixture, summary: { ...triageV2ModelFixture.summary, feature_coverage: undefined } }); expect(screen.getByRole("heading", { name: "Classifier: ready" })).toBeVisible(); expect(screen.getByRole("region", { name: "Saved model feature coverage" })).toHaveTextContent("unknown, not zero");
    });
    it("distinguishes an empty split from a zero-percent observed field", () => {
        const empty = { examples: 0, groups: 0, true_positive: 0, false_positive: 0, true_positive_groups: 0, false_positive_groups: 0, priority_examples: 0, priority_groups: 0, priority_levels: 0 };
        showModel({ ...triageV2ModelFixture, summary: { ...triageV2ModelFixture.summary, samples: { ...triageV2ModelFixture.summary.samples, validation: empty }, feature_coverage: { ...triageCoverageFixture, validation: { ...triageCoverageFixture.validation, legacy_examples: 0 } } } }); fireEvent.click(screen.getByText("Feature coverage by split")); const table = screen.getByRole("table", { name: "ML model feature coverage" }); expect(within(table).getByRole("row", { name: "Body size baseline correlation (Pearson r) 0 / 20 (0%) 0 / 0 (No examples) 0 / 20 (0%)" })).toBeVisible();
    });
    it("loads current v2 observations explicitly and preserves zero and negative values", async () => {
        fetcher.mockResolvedValue(reply(featuresV2Fixture)); render(<FindingFeatures findingId="finding-1" />, { initialEntries: ["/ui"] }); expect(fetcher).not.toHaveBeenCalled(); fireEvent.click(screen.getByRole("button", { name: "Load prepared features" })); fireEvent.click(await screen.findByText("Additional observations (feature schema v2)")); const group = screen.getByRole("group", { name: "Additional finding observations" });
        expect(text(group, "Endpoint category")).toBe("parameterized"); expect(text(group, "Mutation family")).toBe("json"); expect(text(group, "Latency baseline correlation (Pearson r)")).toBe("-0.75"); expect(text(group, "Body size baseline correlation (Pearson r)")).toBe("0"); expect(text(group, "Controlled reproduction match rate")).toBe("0 (0%)"); expect(text(group, "Matched controlled runs")).toBe("0"); expect(fetcher.mock.calls.every(([, init]) => init.method === "GET")).toBe(true);
    });
    it("shows missing/constant correlations and absent rates as not measured, with pair-count zero retained", async () => {
        fetcher.mockResolvedValue(reply({ ...featuresV2Fixture, values: { endpoint_pattern: "literal", baseline_latency_pairs: 0, baseline_body_pairs: 3, reproducibility_rate: 0 }, missing: ["baseline_latency_correlation", "baseline_body_correlation", "reproducibility_rate"] })); render(<FindingFeatures findingId="finding-1" />, { initialEntries: ["/ui"] }); fireEvent.click(screen.getByRole("button", { name: "Load prepared features" })); fireEvent.click(await screen.findByText("Additional observations (feature schema v2)")); const group = screen.getByRole("group", { name: "Additional finding observations" }); expect(text(group, "Latency baseline correlation (Pearson r)")).toBe("Not measured"); expect(text(group, "Body size baseline correlation (Pearson r)")).toBe("Not measured"); expect(text(group, "Controlled reproduction match rate")).toBe("Not measured"); expect(text(group, "Complete latency pairs")).toBe("0"); expect(text(group, "Complete body size pairs")).toBe("3");
    });
    it("keeps the old review snapshot unchanged beside current v2 features", async () => {
        fetcher.mockImplementation(async (url: string) => reply(url.includes("/reviews") ? [reviewFixture] : featuresV2Fixture)); render(<><FindingFeatures findingId="finding-1" /><FindingReview findingId="finding-1" campaignId="campaign-1" initiallyOpen /></>, { initialEntries: ["/ui"] }); fireEvent.click(screen.getByRole("button", { name: "Load prepared features" })); await screen.findByText("Additional observations (feature schema v2)"); fireEvent.click(await screen.findByText("Reviewed feature snapshot")); fireEvent.click(screen.getByText("Additional observations (feature schema v1)")); const saved = screen.getByRole("group", { name: "Saved review observations for revision 1" }); expect(saved).toHaveTextContent("were not recorded"); expect(saved).not.toHaveTextContent("parameterized"); expect(saved.querySelector("dl")).toBeNull(); expect(reviewFixture.features).toEqual(featuresFixture); expect(fetcher.mock.calls.every(([, init]) => init.method === "GET")).toBe(true);
    });
    it("exports mixed dataset snapshots as received and labels counts as this page only", async () => {
        const rows = [{ ...datasetFixture, finding_id: "legacy-example" }, { ...datasetFixture, finding_id: "v2-example", priority: 0, feature_schema_version: 2, features: featuresV2Fixture.values, missing: featuresV2Fixture.missing }]; fetcher.mockResolvedValue(reply(rows)); render(<CampaignDataset campaignId="campaign-1" />, { initialEntries: ["/ui"] }); await screen.findByRole("table", { name: "Labeled dataset examples" }); expect(screen.getByText(/Source feature schemas on this page:/)).toHaveTextContent("v1 (legacy) 1 · v2 1"); fireEvent.click(screen.getByText("Additional observations (feature schema v1)")); expect(screen.getByRole("group", { name: "Dataset observations for legacy-example" })).toHaveTextContent("were not recorded"); fireEvent.click(screen.getByText("Additional observations (feature schema v2)")); expect(text(screen.getByRole("group", { name: "Dataset observations for v2-example" }), "Controlled reproduction match rate")).toBe("0 (0%)"); fireEvent.click(screen.getByRole("button", { name: "Download dataset page (JSON)" })); const exported = JSON.parse(await readBlob(vi.mocked(downloadBlob).mock.calls[0]![0])); expect(exported[0].feature_schema_version).toBe(1); expect(exported[0].features).not.toHaveProperty("reproducibility_rate"); expect(exported[1].feature_schema_version).toBe(2); expect(exported[1].features.reproducibility_rate).toBe(0); expect(exported[1].features.baseline_latency_correlation).toBe(-0.75); expect(exported[1].priority).toBe(0); expect(fetcher.mock.calls.every(([, init]) => init.method === "GET")).toBe(true);
    });
});
