import { beforeEach, afterEach, describe, expect, it, vi } from "vitest";
import { render as renderWithProviders, screen, fireEvent, waitFor, act } from "@/test/test-utils";
import { GRPCDetailViewer } from "@/components/grpc/GRPCDetailViewer";
import { requireAPIToken, setAPIToken } from "@/api/access";
import { grpcDetail, grpcIDs } from "@/test/grpc-fixtures";
const fetcher = vi.fn();
const render = (ui: Parameters<typeof renderWithProviders>[0]) => renderWithProviders(ui, { initialEntries: ["/ui"] });
beforeEach(() => { fetcher.mockReset().mockImplementation(async (url: string) => ({ ok: true, status: 200, json: async () => url.endsWith("raw=true") ? { ...grpcDetail, redacted: false, exchange: { ...grpcDetail.exchange, status_message: "PRIVATE_STATUS", requests: [{ index: 0, bytes: 12, truncated: false, json: { name: "PRIVATE_MESSAGE" } }], request_metadata: { authorization: ["PRIVATE_TOKEN"] } } } : grpcDetail })); vi.stubGlobal("fetch", fetcher); });
afterEach(() => { act(() => setAPIToken("")); vi.unstubAllGlobals(); });

describe("Explicit native gRPC inspection", () => {
    it("opens schema-less capture details without inventing a unary stream shape", async () => {
        fetcher.mockResolvedValueOnce({ ok: true, status: 200, json: async () => ({ ...grpcDetail, exchange: { ...grpcDetail.exchange, schema_id: "", requests: [{ index: 0, bytes: 12, truncated: false, unavailable: "schema_unavailable" }] } }) });
        render(<GRPCDetailViewer kind="recording" id={grpcIDs.recording} />);
        fireEvent.click(screen.getByRole("button", { name: "Open message details" }));
        await screen.findByText("Values redacted");
        expect(screen.getByText(/Stream shape unavailable without a schema/)).toBeInTheDocument();
        expect(screen.getByText(/The protobuf schema is unavailable/)).toBeInTheDocument();
        expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    });
    it("fetches no detail automatically and requires a separate action for private values", async () => {
        render(<GRPCDetailViewer kind="recording" id={grpcIDs.recording} />);
        expect(fetcher).not.toHaveBeenCalled();
        fireEvent.click(screen.getByRole("button", { name: "Open message details" }));
        await screen.findByText("Values redacted");
        expect(fetcher.mock.calls[0]![0]).toBe(`/api/v1/grpc/recordings/${grpcIDs.recording}/detail?raw=false`);
        expect(screen.getByText(/Invalid protobuf wire data/)).toBeInTheDocument();
        expect(screen.getByText(/Status details: 12 bytes \(not decoded\)/)).toBeInTheDocument();
        expect(screen.queryByText(/PRIVATE_/)).not.toBeInTheDocument();
        fireEvent.click(screen.getByRole("button", { name: "Show values (may contain secrets)" }));
        await screen.findByText(/PRIVATE_MESSAGE/);
        expect(fetcher.mock.calls[1]![0]).toBe(`/api/v1/grpc/recordings/${grpcIDs.recording}/detail?raw=true`);
        expect(screen.getByText(/PRIVATE_STATUS/)).toBeInTheDocument();
        expect(localStorage.length).toBe(0); expect(sessionStorage.length).toBe(0);
        fireEvent.click(screen.getByRole("button", { name: "Hide values" }));
        expect(screen.queryByText(/PRIVATE_/)).not.toBeInTheDocument();
        expect(screen.getByText("Values redacted")).toBeInTheDocument();
    });
    it("requires an explicit fresh preview after the API token changes on the same card", async () => {
        setAPIToken("o".repeat(32));
        render(<GRPCDetailViewer kind="recording" id={grpcIDs.recording} />);
        fireEvent.click(screen.getByRole("button", { name: "Open message details" }));
        await screen.findByText("Values redacted");
        fireEvent.click(screen.getByRole("button", { name: "Show values (may contain secrets)" }));
        await screen.findByText(/PRIVATE_MESSAGE/);

        act(() => requireAPIToken());
        expect(screen.queryByText(/PRIVATE_/)).not.toBeInTheDocument();
        act(() => setAPIToken("n".repeat(32)));
        expect(fetcher).toHaveBeenCalledTimes(2);
        expect(screen.queryByText(/PRIVATE_|Values redacted/)).not.toBeInTheDocument();
        fireEvent.click(screen.getByRole("button", { name: "Open message details" }));
        await screen.findByText("Values redacted");
        expect(fetcher.mock.calls[2]![0]).toContain("raw=false");
        expect(new Headers(fetcher.mock.calls[2]![1].headers).get("Authorization")).toBe(`Bearer ${"n".repeat(32)}`);
    });
    it("discards private previews when moving between cards, even if a request resolves late", async () => {
        const view = render(<GRPCDetailViewer kind="recording" id={grpcIDs.recording} />);
        fireEvent.click(screen.getByRole("button", { name: "Open message details" })); await screen.findByText("Values redacted");
        let finish: (value: unknown) => void = () => undefined;
        fetcher.mockImplementationOnce(() => new Promise(resolve => { finish = resolve; }));
        fireEvent.click(screen.getByRole("button", { name: "Show values (may contain secrets)" }));
        const signal = fetcher.mock.calls[fetcher.mock.calls.length - 1]![1].signal as AbortSignal;
        view.rerender(<GRPCDetailViewer kind="finding" id={grpcIDs.finding} />);
        expect(signal.aborted).toBe(true);
        await act(async () => finish({ ok: true, status: 200, json: async () => ({ ...grpcDetail, redacted: false, exchange: { ...grpcDetail.exchange, status_message: "LATE_PRIVATE" } }) }));
        expect(screen.queryByText(/LATE_PRIVATE|Values redacted|Private values visible/)).not.toBeInTheDocument();
        expect(screen.getByRole("button", { name: "Open message details" })).toBeEnabled();
        expect(screen.getByText(/A paired control response was not saved/)).toBeInTheDocument();
    });
    it("withholds unrequested raw data and mismatched identities, then permits a safe retry", async () => {
        fetcher.mockResolvedValueOnce({ ok: true, status: 200, json: async () => ({ ...grpcDetail, redacted: false, exchange: { ...grpcDetail.exchange, status_message: "SHOULD_NOT_RENDER" } }) });
        fetcher.mockResolvedValueOnce({ ok: true, status: 200, json: async () => ({ ...grpcDetail, id: grpcIDs.finding }) });
        render(<GRPCDetailViewer kind="recording" id={grpcIDs.recording} />);
        fireEvent.click(screen.getByRole("button", { name: "Open message details" }));
        expect(await screen.findByRole("alert")).toHaveTextContent("Preview withheld");
        expect(screen.queryByText(/SHOULD_NOT_RENDER/)).not.toBeInTheDocument();
        fireEvent.click(screen.getByRole("button", { name: "Open message details" }));
        await waitFor(() => expect(screen.getByRole("alert")).toHaveTextContent("different gRPC resource"));
        fireEvent.click(screen.getByRole("button", { name: "Open message details" })); await screen.findByText("Values redacted");
    });
    it("keeps incomplete evidence, omitted messages and API limits visible", async () => {
        fetcher.mockResolvedValueOnce({ ok: false, status: 413, json: async () => ({ error: "OUTPUT_TOO_LARGE", message: "preview limit", request_id: "detail-request" }) });
        fetcher.mockResolvedValueOnce({ ok: true, status: 200, json: async () => ({ ...grpcDetail, incomplete: true, exchange: { ...grpcDetail.exchange, request_count: 30, truncated: true, requests: [{ index: 0, bytes: 500, truncated: true, unavailable: "incomplete_message" }] } }) });
        render(<GRPCDetailViewer kind="recording" id={grpcIDs.recording} />);
        fireEvent.click(screen.getByRole("button", { name: "Open message details" }));
        expect(await screen.findByRole("alert")).toHaveTextContent("detail-request");
        fireEvent.click(screen.getByRole("button", { name: "Open message details" }));
        await screen.findByText("Values redacted");
        expect(screen.getByText(/Recording or evidence is incomplete/)).toHaveTextContent("Preview is truncated");
        expect(screen.getByRole("heading", { name: "Request messages · showing 1 of 30" })).toBeInTheDocument();
        expect(screen.getByText(/recorded message is incomplete/)).toBeInTheDocument();
    });
});
