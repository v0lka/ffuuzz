import { expect, it } from "vitest";
import { render, screen } from "@/test/test-utils";
import { FindingDiffViewer } from "../FindingDiffViewer";
import { findingFixture } from "@/test/finding-fixtures";
import type { ArtifactPayload, Exchange } from "@/types/api";

// Both sides travel through the artifact Base64 decoder before the literal comparison.
it("retains large integer and duplicate-key differences through the HTTP finding viewer", () => {
    const exchange = (body: string): Exchange => ({ request_id: "request", started_at: "2026-10-20T00:00:00Z", duration_ms: 1,
        request: { method: "POST", path: "/api", body_b64: btoa(body), body_truncated: false }, response: { status: 200, body_b64: "", body_truncated: false } });
    const original = '{"id":9007199254740992,"key":1,"key":2}', candidate = '{"id":9007199254740993,"key":2}';
    const session = (body: string) => ({ id: "session", schema_version: 1, created_at: "2026-10-20T00:00:00Z", target: { scheme: "http", host: "local.test", port: 80, path: "/" }, entries: [exchange(body)] });
    const artifact: ArtifactPayload = { schema_version: 2, finding_id: findingFixture.id, campaign_id: findingFixture.campaign_id, session: session(candidate), server_error_control_session: session(original), matched_exchange_index: 0 };
    const { container } = render(<FindingDiffViewer finding={findingFixture} artifact={artifact} />, { initialEntries: ["/ui"] });
    expect(container.querySelector('[data-change="removed"] code')?.textContent).toBe(original);
    expect(container.querySelector('[data-change="added"] code')?.textContent).toBe(candidate);
    expect(screen.getByText(/without JSON normalization/)).toBeInTheDocument();
});
