import { useState } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { render, screen, fireEvent } from "@/test/test-utils";
import { CampaignMLFields } from "@/components/CampaignMLFields";
import { mlCapabilities } from "@/test/ml-fixtures";
import type { CampaignMLConfig } from "@/types/ml";
const fetcher = vi.fn();
function Draft({ initial }: { initial?: CampaignMLConfig }) { const [config, setConfig] = useState(initial); return <><CampaignMLFields config={config} onChange={setConfig} /><output aria-label="ML draft">{JSON.stringify(config)}</output></>; }
beforeEach(() => { fetcher.mockReset(); vi.stubGlobal("fetch", fetcher); });
afterEach(() => vi.unstubAllGlobals());
describe("Campaign ML settings", () => {
    it.each([undefined, { isolation_forest: { enabled: false }, embeddings: { enabled: false } }])("renders no disabled cards or network checks for %j", initial => {
        render(<Draft initial={initial} />, { initialEntries: ["/ui"] });
        expect(screen.queryByRole("region")).toBeNull(); expect(screen.queryByRole("checkbox")).toBeNull(); expect(screen.queryByRole("button")).toBeNull(); expect(fetcher).not.toHaveBeenCalled();
    });
    it("retains paused settings until an explicit disable, preserving archived parameters", async () => {
        fetcher.mockImplementation(async () => new Response(JSON.stringify({
            schema_version: 1, advisory: true, paused: true, reason_code: "ML_PAUSED",
            isolation_forest: { available: false, algorithm_version: "", feature_schema_version: 0, min_samples: 0, max_samples: 0, trees: 0, subsample: 0 },
            embeddings: { provider: "", enabled: false, available: false, state: "paused", reason_code: "ML_PAUSED" },
            limits: { max_body_bytes: 0, max_batch: 0, max_cache_entries: 0, fit_timeout_seconds: 0, provider_timeout_seconds: 0 },
        })));
        const initial = { isolation_forest: { enabled: true, seed: 0, training_samples: 128 }, embeddings: { enabled: true, threshold: .4 }, max_control_requests: 5000 };
        render(<Draft initial={initial} />, { initialEntries: ["/ui"] });
        expect(JSON.parse(screen.getByLabelText("ML draft").textContent!)).toEqual(initial); expect(await screen.findByText(/ML is paused/)).toBeInTheDocument();
        fireEvent.click(screen.getByRole("button", { name: "Disable ML for this campaign" }));
        expect(JSON.parse(screen.getByLabelText("ML draft").textContent!)).toEqual({ ...initial, isolation_forest: { ...initial.isolation_forest, enabled: false }, embeddings: { ...initial.embeddings, enabled: false } });
        expect(screen.queryByRole("region")).toBeNull();
    });
    it("offers independent opt-in detectors after checking server availability", async () => {
        fetcher.mockImplementation(async () => new Response(JSON.stringify(mlCapabilities)));
        render(<Draft />, { initialEntries: ["/ui"] });
        fireEvent.click(screen.getByText("Additional anomaly detection"));
        const forest = await screen.findByRole("checkbox", { name: "Isolation Forest" });
        const embeddings = screen.getByRole("checkbox", { name: /Qwen embeddings/ });
        expect(forest).not.toBeChecked(); expect(embeddings).not.toBeChecked();
        fireEvent.click(forest); fireEvent.click(embeddings);
        expect(JSON.parse(screen.getByLabelText("ML draft").textContent!)).toEqual({ isolation_forest: { enabled: true }, embeddings: { enabled: true } });
    });
});
