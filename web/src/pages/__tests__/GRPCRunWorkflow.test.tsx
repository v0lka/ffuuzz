import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { Route, Routes } from "react-router-dom";
import { render, screen, within } from "@/test/test-utils";
import { GRPCObjectPage } from "@/pages/grpc/GRPCObjectPage";
import { GRPCHistoryPage } from "@/pages/grpc/GRPCHistoryPage";
import { grpcCampaign, grpcIDs, grpcRun, grpcRunCampaign } from "@/test/grpc-fixtures";
import type { GRPCCampaign } from "@/types/grpc";

const fetcher = vi.fn();
beforeEach(() => { fetcher.mockReset(); vi.stubGlobal("fetch", fetcher); });
afterEach(() => vi.unstubAllGlobals());
function show(value: unknown) {
    fetcher.mockResolvedValue(new Response(JSON.stringify(value)));
    return render(<Routes><Route path="/grpc/campaigns/:id" element={<GRPCObjectPage kind="campaign" />} /></Routes>, { initialEntries: [`/ui/grpc/campaigns/${grpcIDs.campaign}`] });
}
function field(section: HTMLElement, label: string) { return within(section).getByText(label, { selector: "dt" }).nextElementSibling!; }

// Card and history reads expose saved run facts without replaying input or starting work.
describe("native gRPC saved run UI", () => {
    it("shows the exact seed, lifecycle and complete safe parameters for a selected campaign", async () => {
        show({ ...grpcRunCampaign, run: { ...grpcRun, target_url: "PRIVATE_TARGET", metadata: { authorization: "PRIVATE_TOKEN" }, request_json: "PRIVATE_BODY", tls: { client_key_pem: "PRIVATE_KEY" } } });
        const section = await screen.findByRole("region", { name: "gRPC run details" });
        expect(field(section, "Seed")).toHaveTextContent("9007199254740993");
        expect(field(section, "Run ID")).toHaveTextContent(grpcIDs.campaign);
        expect(field(section, "Algorithm version")).toHaveTextContent(grpcRun.algorithm_version);
        expect(field(section, "Configuration format version")).toHaveTextContent("1");
        expect(field(section, "Schema fingerprint")).toHaveTextContent(grpcRun.schema_digest);
        expect(field(section, "Completion reason")).toHaveTextContent("Duration limit reached");
        expect(field(section, "Started")).not.toHaveTextContent("Not recorded");
        expect(field(section, "Finished")).not.toHaveTextContent("Not recorded");
        for (const [label, value] of [["Maximum mutation tests", "17"], ["RPC budget", "100"], ["Duration limit (seconds)", "60"], ["RPCs per second", "5"], ["Confirmation runs", "3"], ["Input messages", "2"], ["Input bytes", "24"], ["Call mode", "Streaming"]]) expect(field(section, label!)).toHaveTextContent(value!);
        expect(field(section, "Mutation operators")).toHaveTextContent("field removal, boundary values");
        expect(within(section).getByRole("link", { name: grpcIDs.recording })).toHaveAttribute("href", `/ui/grpc/recordings/${grpcIDs.recording}`);
        expect(document.body).not.toHaveTextContent(/PRIVATE_TARGET|PRIVATE_TOKEN|PRIVATE_BODY|PRIVATE_KEY/);
        expect(fetcher.mock.calls.every(([, init]) => init.method === "GET")).toBe(true);
    });
    it("explains an old campaign without inferring seeds, times or settings", async () => {
        show({ ...grpcCampaign, status: "STOPPED" });
        const section = await screen.findByRole("region", { name: "gRPC run details" });
        expect(within(section).getByRole("status")).toHaveTextContent("Saved run parameters are unavailable. Older campaigns do not include them.");
        for (const label of ["Started", "Finished", "Completion reason"]) expect(field(section, label)).toHaveTextContent("Not recorded");
        for (const label of ["Seed", "RPC budget", "Algorithm version", "Recording input"]) expect(within(section).queryByText(label)).not.toBeInTheDocument();
        expect(fetcher).toHaveBeenCalledOnce();
    });
    it("preserves explicit zeros and unary mode without filling in missing operators or recording input", async () => {
        const { recording_id: _unused, ...run } = grpcRun;
        show({ ...grpcRunCampaign, run: { ...run, seed: "0", operators: null, stream: false, request_messages: 0, request_bytes: 0 } });
        const section = await screen.findByRole("region", { name: "gRPC run details" });
        for (const label of ["Seed", "Input messages", "Input bytes"]) expect(field(section, label)).toHaveTextContent(/^0$/);
        expect(field(section, "Call mode")).toHaveTextContent("Unary");
        expect(field(section, "Mutation operators")).toHaveTextContent("None recorded");
        expect(field(section, "Recording input")).toHaveTextContent("Not used");
        expect(within(section).queryByRole("link")).not.toBeInTheDocument();
    });
    it.each([
        ["COMPLETED", "Completed", "FINISHED"], ["TEST_LIMIT", "Test limit reached", "FINISHED"], ["REQUEST_LIMIT", "Request limit reached", "FINISHED"],
        ["DURATION_LIMIT", "Duration limit reached", "FINISHED"], ["USER_STOPPED", "Stopped by user", "STOPPED"], ["RUNTIME_SHUTDOWN", "Server shut down", "STOPPED"],
        ["PROCESS_INTERRUPTED", "Process interrupted", "INTERRUPTED"], ["CANCELED", "Canceled", "STOPPED"], ["EXECUTION_FAILED", "Execution failed", "FAILED"],
        ["STARTUP_FAILED", "Startup failed", "FAILED"], ["STORAGE_LIMIT", "Storage limit reached", "FAILED"],
    ])("distinguishes %s from other completion outcomes", async (completion_reason, label, status) => {
        show({ ...grpcRunCampaign, completion_reason, status });
        const section = await screen.findByRole("region", { name: "gRPC run details" });
        expect(field(section, "Completion reason")).toHaveTextContent(label);
        expect(within(screen.getByRole("region", { name: "gRPC campaign summary" })).getByText(status)).toBeInTheDocument();
        expect(screen.getByRole("button", { name: "Stop gRPC campaign" })).toBeDisabled();
        expect(fetcher.mock.calls.every(([, init]) => init.method === "GET")).toBe(true);
    });
    it("shows the reason in paginated campaign history and marks old campaigns with unavailable parameters", async () => {
        const old: GRPCCampaign = { ...grpcCampaign, id: "66666666-6666-4666-8666-666666666666", status: "STOPPED" };
        fetcher.mockResolvedValue(new Response(JSON.stringify({ items: [grpcRunCampaign, old], limit: 20, offset: 0, redacted: true })));
        render(<GRPCHistoryPage kind="campaign" />, { initialEntries: ["/ui/grpc/campaigns"] });
        expect(await screen.findByText("Duration limit reached")).toBeInTheDocument();
        expect(screen.getByText("Run parameters unavailable")).toBeInTheDocument();
        expect(screen.getByRole("link", { name: grpcIDs.campaign.slice(0, 8) })).toHaveAttribute("href", `/ui/grpc/campaigns/${grpcIDs.campaign}`);
        expect(fetcher).toHaveBeenCalledOnce();
        expect(fetcher.mock.calls[0]![0]).toContain("/grpc/campaigns?limit=20&offset=0");
    });
    it("keeps malformed optional run data as a read error instead of displaying guessed inputs", async () => {
        show({ ...grpcRunCampaign, run: { ...grpcRun, seed: 9007199254740992 } });
        await screen.findByRole("alert");
        expect(screen.queryByRole("region", { name: "gRPC run details" })).not.toBeInTheDocument();
        expect(screen.getByRole("button", { name: "Retry gRPC campaign" })).toBeInTheDocument();
        expect(fetcher).toHaveBeenCalledOnce();
    });
});
