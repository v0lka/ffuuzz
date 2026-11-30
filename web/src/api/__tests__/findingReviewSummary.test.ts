import { afterEach, describe, expect, it, vi } from "vitest";
import { exportFindings, getFinding, listFindings } from "@/api/findings";
import { getCampaignFindings } from "@/api/campaigns";
import { findingFixture } from "@/test/finding-fixtures";

const respond = (value: unknown) => {
    const fetcher = vi.fn().mockResolvedValue(new Response(JSON.stringify(value), { status: 200 }));
    vi.stubGlobal("fetch", fetcher);
    return fetcher;
};
afterEach(() => vi.unstubAllGlobals());

describe("latest human review finding projection", () => {
    it("keeps legacy and null summaries absent and unknown explicitly reviewed", async () => {
        respond(findingFixture);
        expect((await getFinding(findingFixture.id)).human_review).toBeUndefined();
        respond({ ...findingFixture, human_review: null });
        expect((await getFinding(findingFixture.id)).human_review).toBeUndefined();
        respond({ ...findingFixture, human_review: { revision: 2, label: "unknown" } });
        expect((await getFinding(findingFixture.id)).human_review).toEqual({ revision: 2, label: "unknown" });
    });

    it("retains zero, honors cleared priority and allowlists the small summary", async () => {
        respond({ ...findingFixture, human_review: { revision: 3, label: "false_positive", priority: 0, reviewer: "PRIVATE_AUTHOR", reason: "PRIVATE_NOTE", features: { private: true } } });
        expect((await getFinding(findingFixture.id)).human_review).toEqual({ revision: 3, label: "false_positive", priority: 0 });
        respond({ ...findingFixture, human_review: { revision: 4, label: "true_positive", priority: null } });
        expect((await getFinding(findingFixture.id)).human_review).toEqual({ revision: 4, label: "true_positive" });
    });

    it.each([
        { revision: 0, label: "true_positive" },
        { revision: 2, label: "CONFIRMED" },
        { revision: 2, label: "unknown", priority: 0 },
        { revision: 2, label: "true_positive", priority: 4 },
        { revision: "2", label: "true_positive" },
        { revision: 2, label: "false_positive", priority: "0" },
    ])("rejects a malformed summary instead of claiming it is unreviewed: %s", async human_review => {
        respond({ ...findingFixture, human_review });
        await expect(getFinding(findingFixture.id)).rejects.toThrow("invalid finding");
    });

    it("passes full-set filters through global, campaign and export reads", async () => {
        const filters = { severity: "HIGH", review_label: "false_positive", review_priority: "0" };
        for (const read of [() => listFindings({ ...filters, limit: 20, offset: 40 }), () => getCampaignFindings("campaign-1", { ...filters, limit: 20, offset: 40 })]) {
            const fetcher = respond([{ ...findingFixture, human_review: { revision: 2, label: "false_positive", priority: 0 } }]);
            const rows = await read();
            expect(rows[0]!.human_review?.priority).toBe(0);
            const url = new URL(String(fetcher.mock.calls[0]![0]), "http://test.invalid");
            expect(Object.fromEntries(url.searchParams)).toMatchObject({ ...filters, limit: "20", offset: "40" });
        }
        const fetcher = respond({ format: "json", mime_type: "application/json", content: "[]", redacted: true });
        await exportFindings("json", filters, 40);
        expect(Object.fromEntries(new URL(String(fetcher.mock.calls[0]![0]), "http://test.invalid").searchParams)).toMatchObject({ ...filters, limit: "50", offset: "40" });
    });
});
