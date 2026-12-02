import { beforeEach, afterEach, describe, expect, it, vi } from "vitest";
import { Route, Routes } from "react-router-dom";
import { useQueryClient, type QueryClient } from "@tanstack/react-query";
import { render, screen, fireEvent, waitFor, within, act } from "@/test/test-utils";
import GRPCPage from "@/pages/GRPCPage";
import { grpcCampaign, grpcFinding, grpcIDs, grpcOperation, grpcRecording, grpcSchema, grpcStats, grpcStopOperation } from "@/test/grpc-fixtures";
import type { GRPCOperation } from "@/types/grpc";

// Integration tests exercise real API clients and query lifecycle with bounded fake transport.
const fetcher = vi.fn();
let operation: GRPCOperation, campaign = grpcCampaign, finding = grpcFinding;
let networkFailure = false, rejectAction = false, paged = false, runControlsEnabled = false;
let qc: QueryClient;
function CaptureClient() { qc = useQueryClient(); return null; }
function show(path: string) { return render(<><CaptureClient /><Routes><Route path="/grpc/*" element={<GRPCPage />} /></Routes></>, { initialEntries: [`/ui/grpc/${path}`] }); }
const reply = (value: unknown, status = 200) => ({ ok: status < 400, status, json: async () => value });
const posts = () => fetcher.mock.calls.filter(([, init]) => init?.method === "POST");
const replayPath = `replay?schema_id=${grpcIDs.schema}&method=${encodeURIComponent("/test.Echo/Call")}`;
beforeEach(() => {
    campaign = { ...grpcCampaign }; finding = { ...grpcFinding }; operation = { ...grpcOperation, status: "COMPLETED" }; networkFailure = false; rejectAction = false; paged = false; runControlsEnabled = false;
    fetcher.mockReset().mockImplementation(async (raw: string, init?: RequestInit) => {
        const url = new URL(raw, "https://local.test"), path = url.pathname;
        if (init?.method === "POST") {
            if (networkFailure) { networkFailure = false; throw new TypeError("Connection dropped after acceptance"); }
            if (rejectAction) { rejectAction = false; return reply({ error: "GRPC_LIMIT", message: "RPC input exceeds limits", request_id: "grpc-action-request" }, 413); }
            if (path.endsWith("/import/proto")) return reply({ created: true, schema: grpcSchema }, 201);
            if (path.endsWith("/stop") && runControlsEnabled) { operation = grpcStopOperation; return reply(operation, 202); }
            if (path.endsWith("/discover")) operation = { ...grpcOperation, status: "COMPLETED", kind: "discover_grpc", resource_id: grpcIDs.schema, result: { schema_id: grpcIDs.schema, method_count: 2, created: true } };
            else if (path.endsWith("/reproduce")) { finding = { ...finding, reproduced: true, reproduction_calls: 9 }; operation = { ...grpcOperation, status: "COMPLETED", kind: "reproduce_grpc_finding", resource_id: grpcIDs.finding, result: { reproduced: true } }; }
            else if (path.endsWith("/stop")) { campaign = { ...campaign, status: "STOPPED" }; operation = { ...grpcOperation, status: "COMPLETED", kind: "stop_grpc_campaign", resource_id: grpcIDs.campaign, result: campaign }; }
            else if (path.endsWith("/campaigns")) operation = { ...grpcOperation, status: "COMPLETED", kind: "start_grpc_campaign", resource_id: grpcIDs.campaign, result: campaign };
            else operation = { ...grpcOperation, status: "COMPLETED", result: { schema_id: grpcIDs.schema, method: "/test.Echo/Call", status_code: 0, status_name: "OK", duration_ms: 10, queue_wait_ms: 0, request_bytes: 10, response_bytes: 10, request_messages: 1, response_messages: 1, response_decode_error: false, response_limit: false, client_streaming: false, server_streaming: false, stats: grpcStats, redacted: true, recording_id: grpcIDs.recording } };
            return reply({ ...operation, status: "QUEUED", result: undefined, resource_id: undefined }, 202);
        }
        if (path.startsWith("/api/v1/operations/")) return reply(operation);
        if (path.includes("/schemas/")) return reply(paged ? url.searchParams.get("offset") === "50" ? { ...grpcSchema, methods: [grpcSchema.methods[1]], next_offset: undefined } : { ...grpcSchema, methods: [grpcSchema.methods[0]], next_offset: 50 } : grpcSchema);
        if (path === "/api/v1/grpc/recordings") return reply({ items: url.searchParams.get("offset") === "20" ? [] : paged ? Array.from({ length: 20 }, (_, index) => ({ ...grpcRecording, id: index ? `row-${index}` : grpcIDs.recording, private_payload: "LIST_SECRET" })) : [grpcRecording], limit: 20, offset: Number(url.searchParams.get("offset")), redacted: true });
        if (path === "/api/v1/grpc/campaigns") return reply({ items: [campaign], limit: 20, offset: 0, redacted: true });
        if (path === "/api/v1/grpc/findings") return reply({ items: [finding], limit: 20, offset: 0, redacted: true });
        if (path.includes("/recordings/")) return reply(grpcRecording);
        if (path.includes("/campaigns/")) return reply(campaign);
        if (path.includes("/findings/")) return reply(finding);
        return reply({});
    }); vi.stubGlobal("fetch", fetcher);
});
afterEach(() => { vi.unstubAllGlobals(); });

describe("Native gRPC workflows", () => {
    it("keeps protocol tools local and moves from schema to replay and operation status without submitting traffic", async () => {
        show(`schemas/${grpcIDs.schema}`);
        const methods = await screen.findByRole("region", { name: "gRPC schema" });
        const tools = within(screen.getByRole("navigation", { name: "gRPC traffic tools" }));
        for (const [label, route] of [["Recordings", "recordings"], ["Schemas & reflection", "schemas"], ["Replay setup", "replay"], ["Operation status", "operations"]]) {
            expect(tools.getByRole("link", { name: label })).toHaveAttribute("href", `/ui/grpc/${route}`);
        }
        await within(methods).findByText("/test.Echo/Call");
        fireEvent.click(within(methods).getAllByRole("link", { name: "Prepare replay" })[0]!);
        await screen.findByRole("heading", { name: "Replay gRPC request" });
        expect(screen.getByRole("textbox", { name: "gRPC schema ID" })).toHaveValue(grpcIDs.schema);
        expect(screen.getByRole("textbox", { name: "gRPC method path" })).toHaveValue("/test.Echo/Call");
        expect(tools.getByRole("link", { name: "Replay setup" })).toHaveAttribute("aria-current", "page");
        fireEvent.click(tools.getByRole("link", { name: "Operation status" }));
        await screen.findByRole("heading", { name: "gRPC operation status" });
        expect(screen.getByRole("textbox", { name: "gRPC operation ID" })).toHaveValue("");
        expect(posts()).toHaveLength(0);
    });

    // Production RunControls acceptance is independent of the campaign's terminal write.
    it("accepts a RunControls stop receipt while the campaign remains running", async () => {
        runControlsEnabled = true; show(`campaigns/${grpcIDs.campaign}`);
        const summary = await screen.findByRole("region", { name: "gRPC campaign summary" });
        fireEvent.click(screen.getByRole("button", { name: "Stop gRPC campaign" }));
        await screen.findByText(/does not confirm that the campaign has stopped/);
        expect(within(summary).getByText("RUNNING")).toBeInTheDocument();
        expect(within(summary).queryByText("STOPPED")).not.toBeInTheDocument();
        expect(qc.getQueryData(["grpc", "campaign", grpcIDs.campaign])).toMatchObject({ status: "RUNNING" });
        expect(screen.queryByRole("alert")).not.toBeInTheDocument();
        campaign = { ...campaign, status: "STOPPED" };
        await waitFor(() => expect(screen.getByRole("button", { name: "Refresh gRPC campaign" })).toBeEnabled());
        fireEvent.click(screen.getByRole("button", { name: "Refresh gRPC campaign" }));
        await within(summary).findByText("STOPPED");
        expect(posts()).toHaveLength(1); expect(posts()[0]![0]).toBe(`/api/v1/grpc/campaigns/${grpcIDs.campaign}/stop`);
        expect(JSON.parse(String(posts()[0]![1].body))).toEqual({});
    });
    it("retries an uncertain Stop without a request key or a duplicate click submission", async () => {
        runControlsEnabled = true; networkFailure = true; show(`campaigns/${grpcIDs.campaign}`);
        const summary = await screen.findByRole("region", { name: "gRPC campaign summary" });
        const button = screen.getByRole("button", { name: "Stop gRPC campaign" });
        fireEvent.click(button); fireEvent.click(button);
        expect(await screen.findByRole("alert")).toHaveTextContent("Connection dropped");
        expect(posts()).toHaveLength(1);
        expect(screen.getByText(/Retrying Stop targets the same campaign run/)).toBeInTheDocument();
        expect(screen.queryByText(/reuses the same request key/)).not.toBeInTheDocument();
        fireEvent.click(button); await screen.findByText(/does not confirm that the campaign has stopped/);
        expect(posts()).toHaveLength(2);
        for (const [path, init] of posts()) {
            expect(path).toBe(`/api/v1/grpc/campaigns/${grpcIDs.campaign}/stop`);
            expect(JSON.parse(String(init.body))).toEqual({});
            expect(new Headers(init.headers).get("Content-Type")).toBe("application/json");
        }
        expect(within(summary).getByText("RUNNING")).toBeInTheDocument();
    });
    it("recovers an uncertain Stop receipt after a fresh read shows the run stopped", async () => {
        runControlsEnabled = true; networkFailure = true; show(`campaigns/${grpcIDs.campaign}`);
        fireEvent.click(await screen.findByRole("button", { name: "Stop gRPC campaign" }));
        await screen.findByText(/Retrying Stop targets the same campaign run/);
        campaign = { ...campaign, status: "STOPPED" };
        fireEvent.click(screen.getByRole("button", { name: "Refresh gRPC campaign" }));
        await screen.findByText("STOPPED");
        const retry = screen.getByRole("button", { name: "Stop gRPC campaign" });
        expect(retry).toBeEnabled();
        fireEvent.click(retry);
        expect(await screen.findByRole("region", { name: "gRPC operation" })).toHaveTextContent(grpcIDs.operation);
        expect(posts().map(([path, init]) => [path, init.body])).toEqual(Array(2).fill([`/api/v1/grpc/campaigns/${grpcIDs.campaign}/stop`, "{}"]));
    });
    it("keeps polling a running campaign after its Stop receipt completes", async () => {
        vi.useFakeTimers(); runControlsEnabled = true;
        const view = show(`campaigns/${grpcIDs.campaign}`);
        try {
            await act(async () => { await vi.advanceTimersByTimeAsync(10); });
            fireEvent.click(screen.getByRole("button", { name: "Stop gRPC campaign" }));
            await act(async () => { await vi.advanceTimersByTimeAsync(10); });
            const summary = screen.getByRole("region", { name: "gRPC campaign summary" });
            expect(screen.getByText(/does not confirm that the campaign has stopped/)).toBeInTheDocument();
            expect(within(summary).getByText("RUNNING")).toBeInTheDocument();
            campaign = { ...campaign, status: "STOPPED" };
            await act(async () => { await vi.advanceTimersByTimeAsync(1600); });
            expect(within(summary).getByText("STOPPED")).toBeInTheDocument();
            const reads = fetcher.mock.calls.filter(([path]) => String(path) === `/api/v1/grpc/campaigns/${grpcIDs.campaign}`).length;
            await act(async () => { await vi.advanceTimersByTimeAsync(3000); });
            expect(fetcher.mock.calls.filter(([path]) => String(path) === `/api/v1/grpc/campaigns/${grpcIDs.campaign}`)).toHaveLength(reads);
            expect(posts()).toHaveLength(1);
        } finally { view.unmount(); vi.useRealTimers(); }
    });
    it("paginates safe recording summaries and opens a card without fetching message values", async () => {
        paged = true; show("recordings");
        await screen.findByRole("link", { name: grpcIDs.recording.slice(0, 8) });
        expect(screen.getAllByText("Unary")).toHaveLength(20); expect(screen.queryByText(/LIST_SECRET/)).not.toBeInTheDocument();
        expect(fetcher.mock.calls.some(([url]) => String(url).includes("/detail"))).toBe(false);
        fireEvent.click(screen.getByRole("button", { name: "Next" })); await screen.findByText("No gRPC recordings in this page.");
        expect(fetcher.mock.calls.some(([url]) => String(url).includes("offset=20"))).toBe(true);
        fireEvent.click(screen.getByRole("button", { name: "Previous" })); fireEvent.click(await screen.findByRole("link", { name: grpcIDs.recording.slice(0, 8) }));
        await screen.findByRole("region", { name: "gRPC recording summary" });
        expect(screen.getByRole("button", { name: "Open message details" })).toBeInTheDocument();
        expect(fetcher.mock.calls.some(([url]) => String(url).includes("/detail"))).toBe(false);
        expect(screen.getByRole("link", { name: "Create campaign from recording" })).toHaveAttribute("href", `/ui/grpc/campaigns/new?recording_id=${grpcIDs.recording}&schema_id=${grpcIDs.schema}`);
    });
    it("opens schema-less capture history and its card with an unknown stream shape", async () => {
        const capture = { ...grpcRecording, schema_id: "", streaming_shape_known: false };
        const original = fetcher.getMockImplementation()!;
        fetcher.mockImplementation((raw: string, init?: RequestInit) => {
            const path = new URL(raw, "https://local.test").pathname;
            if (path === "/api/v1/grpc/recordings") return Promise.resolve(reply({ items: [capture], limit: 20, offset: 0, redacted: true }));
            if (path === `/api/v1/grpc/recordings/${grpcIDs.recording}`) return Promise.resolve(reply(capture));
            return original(raw, init);
        });
        show("recordings");
        const link = await screen.findByRole("link", { name: grpcIDs.recording.slice(0, 8) });
        expect(screen.getByText("Stream shape unknown")).toBeInTheDocument();
        expect(screen.queryByText("Unary")).not.toBeInTheDocument();
        fireEvent.click(link);
        const summary = await screen.findByRole("region", { name: "gRPC recording summary" });
        expect(summary).toHaveTextContent("Stream shape unavailable without a schema");
        expect(summary).toHaveTextContent("supply an explicit schema for replay");
        expect(screen.getByRole("button", { name: "Open message details" })).toBeEnabled();
        expect(screen.queryByRole("alert")).not.toBeInTheDocument();
        expect(posts()).toHaveLength(0);
    });
    it("imports dependency files using editable virtual paths and opens paginated schema methods", async () => {
        paged = true; show("schemas");
        const input = screen.getByLabelText("Proto files");
        const makeFile = (name: string, content: string) => { const file = new File([content], name); Object.defineProperty(file, "text", { value: async () => content }); return file; };
        const source = 'syntax="proto3"; import "common/types.proto"; service Echo {}';
        fireEvent.change(input, { target: { files: [makeFile("echo.proto", source), makeFile("types.proto", 'syntax="proto3"; message Input {}')] } });
        await screen.findByLabelText("Proto virtual path 2"); fireEvent.change(screen.getByLabelText("Proto virtual path 2"), { target: { value: "common/types.proto" } });
        expect(posts()).toHaveLength(0); fireEvent.click(screen.getByRole("button", { name: "Import proto schema" }));
        fireEvent.click(await screen.findByRole("link", { name: "Open schema methods" }));
        await screen.findByText("/test.Echo/Call"); fireEvent.click(screen.getByRole("button", { name: "Load more methods" })); await screen.findByText("/test.Echo/Chat");
        expect(JSON.parse(String(posts()[0]![1].body))).toEqual({ files: [{ name: "echo.proto", content: source }, { name: "common/types.proto", content: 'syntax="proto3"; message Input {}' }] });
        expect(fetcher.mock.calls.some(([url]) => String(url).includes("/schemas/") && String(url).includes("offset=50"))).toBe(true);
    });
    it("rejects oversized proto files locally without sending their contents", async () => {
        show("schemas"); fireEvent.change(screen.getByLabelText("Proto files"), { target: { files: [new File(["x".repeat(131073)], "large.proto")] } });
        expect(await screen.findByRole("alert")).toHaveTextContent("128 KiB"); expect(posts()).toHaveLength(0);
    });
    it("discovers through reflection only after explicit submission and links the accepted schema", async () => {
        show("schemas"); const region = screen.getByRole("region", { name: "gRPC reflection" });
        expect(posts()).toHaveLength(0); fireEvent.change(within(region).getByLabelText("gRPC target origin"), { target: { value: "https://rpc.test:443" } });
        fireEvent.change(within(region).getByLabelText("gRPC metadata JSON"), { target: { value: '{"authorization":["PRIVATE_TOKEN"]}' } });
        fireEvent.click(within(region).getByRole("button", { name: "Discover gRPC schema" }));
        await within(region).findByRole("link", { name: "Open schema" });
        const body = JSON.parse(String(posts()[0]![1].body)); expect(body.request.target_url).toBe("https://rpc.test:443"); expect(body.request.metadata.authorization).toEqual(["PRIVATE_TOKEN"]); expect(body.request.messages).toBeUndefined();
        expect(within(region).getByLabelText("gRPC metadata JSON")).toHaveValue("{}");
        expect(JSON.stringify(qc.getQueryCache().getAll().map(query => [query.queryKey, query.state.data]))).not.toContain("PRIVATE_TOKEN");
    });
    it("reuses the same request key after an ambiguous replay failure and clears accepted secrets", async () => {
        networkFailure = true; show(replayPath); await screen.findByLabelText("Select gRPC schema method");
        fireEvent.change(screen.getByLabelText("gRPC target origin"), { target: { value: "https://rpc.test" } });
        const original = '{"id":9007199254740993,"name":"PRIVATE_MESSAGE"}';
        fireEvent.change(screen.getByLabelText("gRPC request message 1"), { target: { value: original } });
        fireEvent.change(screen.getByLabelText("gRPC metadata JSON"), { target: { value: '{"authorization":["PRIVATE_TOKEN"]}' } });
        fireEvent.change(screen.getByLabelText("Client certificate PEM"), { target: { value: "CLIENT_CERT" } }); fireEvent.change(screen.getByLabelText("Client key PEM"), { target: { value: "PRIVATE_KEY" } });
        const button = screen.getByRole("button", { name: "Replay gRPC request" }); fireEvent.click(button); fireEvent.click(button);
        expect(await screen.findByRole("alert")).toHaveTextContent("Connection dropped"); expect(posts()).toHaveLength(1);
        fireEvent.click(button); await screen.findByRole("link", { name: "Open recorded RPC" });
        expect(posts()).toHaveLength(2); const first = JSON.parse(String(posts()[0]![1].body)), second = JSON.parse(String(posts()[1]![1].body));
        expect(first.request_key).toBeTruthy(); expect(first).toEqual(second); expect(second.request.request_json).toBe(original); expect(second.record).toBe(true);
        expect(screen.getByLabelText("gRPC request message 1")).toHaveValue("{}"); expect(screen.getByLabelText("gRPC metadata JSON")).toHaveValue("{}"); expect(screen.getByLabelText("Client key PEM")).toHaveValue("");
        expect(JSON.stringify(qc.getQueryCache().getAll().map(query => [query.queryKey, query.state.data]))).not.toMatch(/PRIVATE_TOKEN|PRIVATE_MESSAGE|PRIVATE_KEY/);
        expect(qc.getMutationCache().getAll()).toHaveLength(0); expect(localStorage.length).toBe(0);
    });
    it("submits a finite ordered stream and enforces its message count before traffic", async () => {
        show(`replay?schema_id=${grpcIDs.schema}&method=${encodeURIComponent("/test.Echo/Chat")}`);
        await waitFor(() => expect(screen.getByLabelText("gRPC call type")).toHaveValue("bidi"));
        fireEvent.change(screen.getByLabelText("gRPC target origin"), { target: { value: "http://rpc.test:50051" } });
        fireEvent.change(screen.getByLabelText("gRPC request message 1"), { target: { value: '{"name":"first"}' } }); fireEvent.click(screen.getByRole("button", { name: "Add input message" }));
        fireEvent.change(screen.getByLabelText("gRPC request message 2"), { target: { value: '{"name":"second"}' } }); fireEvent.change(screen.getByLabelText("gRPC stream message limit"), { target: { value: "1" } });
        fireEvent.click(screen.getByRole("button", { name: "Replay gRPC request" })); expect(await screen.findByRole("alert")).toHaveTextContent("message count exceeds"); expect(posts()).toHaveLength(0);
        fireEvent.change(screen.getByLabelText("gRPC stream message limit"), { target: { value: "2" } }); fireEvent.click(screen.getByRole("button", { name: "Replay gRPC request" })); await screen.findByRole("link", { name: "Open recorded RPC" });
        const request = JSON.parse(String(posts()[0]![1].body)).request; expect(request.stream).toBe(true); expect(request.messages).toEqual([{ request_json: '{"name":"first"}' }, { request_json: '{"name":"second"}' }]); expect(request.max_messages).toBe(2); expect(request.request_json).toBeUndefined();
    });
    it("shows local input validation and structured backend limits without losing a draft", async () => {
        show(replayPath); await screen.findByLabelText("Select gRPC schema method");
        fireEvent.change(screen.getByLabelText("gRPC target origin"), { target: { value: "https://rpc.test/private" } }); fireEvent.click(screen.getByRole("button", { name: "Replay gRPC request" }));
        expect(await screen.findByRole("alert")).toHaveTextContent("without credentials, path, query or fragment"); expect(posts()).toHaveLength(0);
        fireEvent.change(screen.getByLabelText("gRPC target origin"), { target: { value: "https://rpc.test" } }); fireEvent.change(screen.getByLabelText("gRPC metadata JSON"), { target: { value: '{"authorization":"bad type"}' } }); fireEvent.click(screen.getByRole("button", { name: "Replay gRPC request" }));
        expect(await screen.findByRole("alert")).toHaveTextContent("1–16 string values"); expect(posts()).toHaveLength(0);
        fireEvent.change(screen.getByLabelText("gRPC metadata JSON"), { target: { value: "{}" } }); rejectAction = true; fireEvent.click(screen.getByRole("button", { name: "Replay gRPC request" }));
        expect(await screen.findByRole("alert")).toHaveTextContent("GRPC_LIMIT"); expect(screen.getByRole("alert")).toHaveTextContent("grpc-action-request"); expect(screen.getByLabelText("gRPC target origin")).toHaveValue("https://rpc.test");
    });
    it("starts from a saved recording without reconstructing its private input, then stops by operation", async () => {
        show(`campaigns/new?recording_id=${grpcIDs.recording}&schema_id=${grpcIDs.schema}`);
        expect(screen.queryByLabelText("gRPC request message 1")).not.toBeInTheDocument(); expect(screen.queryByLabelText("gRPC metadata JSON")).not.toBeInTheDocument();
        fireEvent.change(screen.getByLabelText("Maximum mutation tests"), { target: { value: "3" } }); fireEvent.click(screen.getByRole("button", { name: "Start gRPC campaign" }));
        fireEvent.click(await screen.findByRole("link", { name: "Open campaign" }));
        const config = JSON.parse(String(posts()[0]![1].body)).config; expect(config.recording_id).toBe(grpcIDs.recording); expect(config.max_tests).toBe(3); expect(config.request.request_json).toBeUndefined(); expect(config.request.metadata).toBeUndefined(); expect(config.operators).toHaveLength(6);
        await screen.findByRole("region", { name: "gRPC campaign summary" }); fireEvent.click(screen.getByRole("button", { name: "Stop gRPC campaign" }));
        await waitFor(() => expect(within(screen.getByRole("region", { name: "gRPC campaign summary" })).getByText("STOPPED")).toBeInTheDocument());
        expect(posts()[posts().length - 1]![0]).toBe(`/api/v1/grpc/campaigns/${grpcIDs.campaign}/stop`); expect(screen.getByRole("button", { name: "Stop gRPC campaign" })).toBeDisabled();
        expect(JSON.parse(String(posts()[0]![1].body)).request_key).toBeTruthy();
        expect(JSON.parse(String(posts()[posts().length - 1]![1].body))).toEqual({});
        fireEvent.click(screen.getByRole("button", { name: "Export report" })); expect(screen.queryByLabelText("Report artifact content")).not.toBeInTheDocument();
    });
    it("filters native findings by campaign and follows an explicit reproduction result", async () => {
        show(`findings?campaign_id=${grpcIDs.campaign}`); fireEvent.click(await screen.findByRole("link", { name: grpcIDs.finding.slice(0, 8) }));
        expect(fetcher.mock.calls.some(([url]) => String(url).includes(`campaign_id=${grpcIDs.campaign}`))).toBe(true);
        await screen.findByRole("region", { name: "gRPC finding summary" }); expect(screen.getByText(/does not establish a vulnerability/)).toBeInTheDocument();
        fireEvent.click(screen.getByRole("button", { name: "Reproduce gRPC finding" })); await screen.findByText("Protocol anomaly reproduction: matched.");
        await waitFor(() => expect(screen.getByText(/Reproduction: matched · 9 issued RPCs/)).toBeInTheDocument());
        expect(posts()).toHaveLength(1); expect(posts()[0]![0]).toBe(`/api/v1/grpc/findings/${grpcIDs.finding}/reproduce`);
    });
    it("starts a campaign with explicit protobuf input and a selected mutation operator", async () => {
        show(`campaigns/new?schema_id=${grpcIDs.schema}&method=${encodeURIComponent("/test.Echo/Call")}`);
        await screen.findByLabelText("Select gRPC schema method");
        fireEvent.change(screen.getByLabelText("gRPC target origin"), { target: { value: "http://rpc.test:50051" } });
        fireEvent.change(screen.getByLabelText("gRPC request message 1"), { target: { value: '{"name":"seed"}' } });
        for (const box of screen.getAllByRole("checkbox")) if (box.parentElement?.textContent !== "field removal") fireEvent.click(box);
        fireEvent.change(screen.getByLabelText("Maximum mutation tests"), { target: { value: "3" } });
        fireEvent.click(screen.getByRole("button", { name: "Start gRPC campaign" }));
        await screen.findByRole("link", { name: "Open campaign" });
        const config = JSON.parse(String(posts()[0]![1].body)).config;
        expect(config).toMatchObject({ max_tests: 3, operators: ["field_removal"], request: { schema_id: grpcIDs.schema, method: "/test.Echo/Call", request_json: '{"name":"seed"}', target_url: "http://rpc.test:50051" } });
        expect(config.recording_id).toBeUndefined();
    });
    it.each([
        ["opaque JSON bytes", "gRPC request message 1", '{"name":"value"}', '{ "name":"value" }'],
        ["metadata value order", "gRPC metadata JSON", '{"x-fixture":["a","b"]}', '{"x-fixture":["b","a"]}'],
    ])("requires an explicit fresh action when %s change", async (_label, field, original, changed) => {
        networkFailure = true; show(replayPath); await screen.findByLabelText("Select gRPC schema method");
        fireEvent.change(screen.getByLabelText("gRPC target origin"), { target: { value: "http://rpc.test" } });
        fireEvent.change(screen.getByLabelText(field), { target: { value: original } });
        fireEvent.click(screen.getByRole("button", { name: "Replay gRPC request" })); await screen.findByRole("alert");
        fireEvent.change(screen.getByLabelText(field), { target: { value: changed } });
        fireEvent.click(screen.getByRole("button", { name: "Replay gRPC request" }));
        await screen.findByText(/Restore the original gRPC options/);
        expect(posts()).toHaveLength(1);
        fireEvent.click(screen.getByRole("button", { name: "Prepare another action" }));
        fireEvent.click(screen.getByRole("button", { name: "Replay gRPC request" })); await screen.findByRole("link", { name: "Open recorded RPC" });
        expect(JSON.parse(String(posts()[0]![1].body)).request_key).not.toBe(JSON.parse(String(posts()[1]![1].body)).request_key);
    });
    it("retains the ad-hoc Replay key after leaving and reconstructing its input", async () => {
        networkFailure = true; show("replay");
        async function submit() {
            fireEvent.change(await screen.findByLabelText("gRPC schema ID"), { target: { value: grpcIDs.schema } });
            fireEvent.click(screen.getByRole("button", { name: "Load schema methods" }));
            fireEvent.change(await screen.findByLabelText("Select gRPC schema method"), { target: { value: "/test.Echo/Call" } });
            fireEvent.change(screen.getByLabelText("gRPC target origin"), { target: { value: "http://rpc.test:50051" } });
            fireEvent.click(screen.getByRole("button", { name: "Replay gRPC request" }));
        }
        await submit();
        await screen.findByText(/Connection dropped after acceptance/);
        fireEvent.click(screen.getByRole("link", { name: "All gRPC recordings" }));
        fireEvent.click(await screen.findByRole("link", { name: "Configure replay" }));
        expect(posts()).toHaveLength(1);
        await submit();
        await screen.findByRole("link", { name: "Open recorded RPC" });
        expect(posts()).toHaveLength(2);
        expect(posts()[1]![1].body).toBe(posts()[0]![1].body);
    });
    it("keeps incomplete recordings readable while disabling replay and campaign seeding", async () => {
        fetcher.mockResolvedValueOnce(reply({ ...grpcRecording, incomplete: true, streaming_shape_known: false }));
        show(`recordings/${grpcIDs.recording}`); await screen.findByRole("region", { name: "gRPC recording summary" });
        expect(screen.getByText(/Stream shape unavailable/)).toBeInTheDocument();
        expect(screen.getByRole("button", { name: "Replay saved gRPC recording" })).toBeDisabled();
        expect(screen.queryByRole("link", { name: "Create campaign from recording" })).not.toBeInTheDocument();
        expect(screen.getByRole("button", { name: "Open message details" })).toBeEnabled(); expect(posts()).toHaveLength(0);
    });
    it("reuses the saved replay key only after the original inputs are restored", async () => {
        networkFailure = true; show(`recordings/${grpcIDs.recording}`);
        const first = await screen.findByRole("button", { name: "Replay saved gRPC recording" });
        const credentials = [["Client certificate PEM", "SYNTHETIC_CERTIFICATE"], ["Client key PEM", "SYNTHETIC_PRIVATE_KEY"]] as const;
        const restoreOptions = (reverse = false) => {
            fireEvent.change(screen.getByLabelText("Replay recording schema override"), { target: { value: grpcIDs.schema } });
            for (const [label, value] of reverse ? [...credentials].reverse() : credentials) {
                fireEvent.change(screen.getByLabelText(label), { target: { value } });
            }
        };
        restoreOptions();
        fireEvent.click(first);
        await screen.findByText(/Retrying unchanged input reuses the same request key/);
        expect(JSON.stringify(qc.getQueryData(["local-command", "grpc-action", `recording:${grpcIDs.recording}`]))).not.toContain("SYNTHETIC_PRIVATE_KEY");
        fireEvent.click(screen.getByRole("link", { name: "Back to gRPC recordings" }));
        fireEvent.click(await screen.findByRole("link", { name: grpcIDs.recording.slice(0, 8) }));
        await screen.findByText(/Retrying unchanged input reuses the same request key/);
        expect(posts()).toHaveLength(1);
        fireEvent.click(await screen.findByRole("button", { name: "Replay saved gRPC recording" }));
        await screen.findByText(/Restore the original gRPC options/);
        expect(posts()).toHaveLength(1);
        restoreOptions(true);
        const rootCA = screen.getByLabelText("Root CA PEM");
        fireEvent.change(rootCA, { target: { value: "SYNTHETIC_TEMPORARY_CA" } });
        fireEvent.change(rootCA, { target: { value: "" } });
        fireEvent.click(screen.getByRole("button", { name: "Replay saved gRPC recording" }));
        await screen.findByRole("region", { name: "gRPC operation" });
        expect(posts()).toHaveLength(2);
        expect(JSON.parse(String(posts()[1]![1].body))).toEqual(JSON.parse(String(posts()[0]![1].body)));
    });
    it("retains the gRPC Start key after leaving and reopening the campaign form", async () => {
        networkFailure = true; show(`recordings/${grpcIDs.recording}`);
        fireEvent.click(await screen.findByRole("link", { name: "Create campaign from recording" }));
        fireEvent.click(await screen.findByRole("button", { name: "Start gRPC campaign" }));
        await screen.findByText(/Connection dropped after acceptance/);
        fireEvent.click(screen.getByRole("link", { name: grpcIDs.recording }));
        fireEvent.click(await screen.findByRole("link", { name: "Create campaign from recording" }));
        expect(posts()).toHaveLength(1);
        fireEvent.click(await screen.findByRole("button", { name: "Start gRPC campaign" }));
        await screen.findByRole("link", { name: "Open campaign" });
        expect(posts()).toHaveLength(2);
        expect(posts()[1]![1].body).toBe(posts()[0]![1].body);
    });
    it("exposes a failed list request and recovers through manual refresh", async () => {
        fetcher.mockResolvedValueOnce(reply({ error: "DATABASE_UNAVAILABLE", message: "History is unavailable", request_id: "grpc-history-error" }, 503));
        show("recordings"); expect(await screen.findByRole("alert")).toHaveTextContent("grpc-history-error");
        fireEvent.click(screen.getByRole("button", { name: "Refresh gRPC recordings" }));
        await screen.findByRole("link", { name: grpcIDs.recording.slice(0, 8) }); expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    });
    it("polls accepted operations, stops at completion and never resends the RPC", async () => {
        vi.useFakeTimers(); operation = { ...grpcOperation, status: "RUNNING" }; const view = show(`operations/${grpcIDs.operation}`);
        try { await act(async () => { await vi.advanceTimersByTimeAsync(10); }); expect(screen.getByText("RUNNING")).toBeInTheDocument(); operation = { ...operation, status: "COMPLETED" };
            await act(async () => { await vi.advanceTimersByTimeAsync(1100); }); expect(screen.getByText("COMPLETED")).toBeInTheDocument(); const calls = fetcher.mock.calls.length;
            await act(async () => { await vi.advanceTimersByTimeAsync(5000); }); expect(fetcher).toHaveBeenCalledTimes(calls); expect(posts()).toHaveLength(0);
        } finally { view.unmount(); vi.useRealTimers(); }
    });
    it("pauses failed status polling and permits a manual read without resubmitting traffic", async () => {
        vi.useFakeTimers(); operation = { ...grpcOperation, status: "RUNNING" };
        const initial = fetcher.getMockImplementation()!; let unavailable = false;
        fetcher.mockImplementation((raw: string, init?: RequestInit) => unavailable && raw.includes("/operations/") ? Promise.resolve(reply({ error: "TEMPORARY_UNAVAILABLE", message: "Status read failed", request_id: "operation-read" }, 503)) : initial(raw, init));
        const view = show(`operations/${grpcIDs.operation}`);
        try {
            await act(async () => { await vi.advanceTimersByTimeAsync(10); }); expect(screen.getByText("RUNNING")).toBeInTheDocument(); unavailable = true;
            await act(async () => { await vi.advanceTimersByTimeAsync(1100); }); expect(screen.getByRole("alert")).toHaveTextContent("operation-read");
            const calls = fetcher.mock.calls.length; await act(async () => { await vi.advanceTimersByTimeAsync(5000); }); expect(fetcher).toHaveBeenCalledTimes(calls);
            unavailable = false; operation = { ...operation, status: "FAILED", error_code: "GRPC_TARGET_ERROR" };
            fireEvent.click(screen.getByRole("button", { name: "Refresh operation" })); await act(async () => { await vi.advanceTimersByTimeAsync(10); });
            expect(screen.getByText("FAILED")).toBeInTheDocument(); expect(screen.getByText(/Operation ended: GRPC_TARGET_ERROR/)).toBeInTheDocument(); expect(posts()).toHaveLength(0);
        } finally { view.unmount(); vi.useRealTimers(); }
    });
});

// Adding another schema page cannot discard a manually selected streaming draft.
it("preserves call type and all input messages while paging schema methods", async () => {
    paged = true;
    show(`replay?schema_id=${grpcIDs.schema}&method=/test.Echo/Call`);
    await screen.findByRole("option", { name: /\/test.Echo\/Call/ });
    fireEvent.change(screen.getByLabelText("gRPC call type"), { target: { value: "client" } });
    fireEvent.change(screen.getByLabelText("gRPC request message 1"), { target: { value: '{"name":"first"}' } });
    fireEvent.click(screen.getByRole("button", { name: "Add input message" }));
    fireEvent.change(screen.getByLabelText("gRPC request message 2"), { target: { value: '{"name":"second"}' } });
    fireEvent.click(screen.getByRole("button", { name: "Load more schema methods" }));
    await screen.findByRole("option", { name: /\/test.Echo\/Chat/ });
    expect(screen.getByLabelText("gRPC call type")).toHaveValue("client");
    expect(screen.getByLabelText("gRPC request message 1")).toHaveValue('{"name":"first"}');
    expect(screen.getByLabelText("gRPC request message 2")).toHaveValue('{"name":"second"}');
    expect(posts()).toHaveLength(0);
});
