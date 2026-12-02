import { afterEach, describe, expect, it, vi } from "vitest";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { useCreateFindingReview } from "../assessment";
import { reviewFixture } from "@/test/assessment-fixtures";

afterEach(() => vi.unstubAllGlobals());
function ReviewAction() {
    const review = useCreateFindingReview("finding-1", "campaign-1");
    return <button onClick={() => review.mutate({ label: "unknown", reviewer: "Reviewer", reason: "", expected_revision: 0 })}>{review.status}</button>;
}

describe("human review read projections", () => {
    it("refreshes finding detail and every affected list without refreshing immutable analysis inputs", async () => {
        const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } });
        const affected = [
            ["findings", "detail", "finding-1"],
            ["findings", "list", { review_label: "unreviewed", offset: 20 }],
            ["findings", "list", { review_priority: "0" }],
            ["campaigns", "findings", "campaign-1", { review_label: "unknown" }],
        ];
        const retained = ["findings", "analysisInput", "finding-1", "attempt-1"];
        const other = ["campaigns", "findings", "campaign-2", {}];
        for (const key of [...affected, retained, other]) client.setQueryData(key, { marker: "saved" });
        vi.stubGlobal("fetch", vi.fn(async () => new Response(JSON.stringify({ ...reviewFixture, label: "unknown", finding_id: "finding-1" }), { status: 201 })));
        render(<QueryClientProvider client={client}><ReviewAction /></QueryClientProvider>);
        fireEvent.click(screen.getByRole("button", { name: "idle" }));
        await waitFor(() => expect(screen.getByRole("button", { name: "success" })).toBeInTheDocument());
        for (const key of affected) expect(client.getQueryState(key)?.isInvalidated).toBe(true);
        expect(client.getQueryState(retained)?.isInvalidated).toBe(false);
        expect(client.getQueryState(other)?.isInvalidated).toBe(false);
        client.clear();
    });
});
