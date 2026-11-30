import { afterEach, expect, it, vi } from "vitest";
import { fireEvent, render, screen, waitFor } from "@/test/test-utils";
import { LocalModelSettings } from "../LocalModelSettings";
import ConfigForm from "../ConfigForm";
import { configFixture } from "@/test/config-fixtures";

const status = { supported: true, models: [{ id: "qwen3.5-9b-q5_k_m", name: "Qwen3.5-9B · Q5_K_M", filename: "Qwen3.5-9B-Q5_K_M.gguf", bytes: 6577841376, sha256: "reviewed-digest" }], runtime_version: "b11669", state: "not_prepared", completed_bytes: 0, total_bytes: 0, error_code: "", model_available: false, active_requests: 0 };
const reply = (data: unknown) => ({ ok: true, status: 200, json: async () => data });
afterEach(() => vi.unstubAllGlobals());

it("only reads status on mount; never downloads or launches a model", async () => {
    const fetcher = vi.fn(async (_url: string, _init?: RequestInit) => reply(status)); vi.stubGlobal("fetch", fetcher);
    render(<LocalModelSettings />, { initialEntries: ["/ui/config"] });
    await screen.findByText("Not prepared");
    expect(fetcher).toHaveBeenCalledTimes(1);
    expect(fetcher.mock.calls[0]?.[0]).toBe("/api/v1/local-model");
    expect(screen.getByRole("button", { name: "Verify file and prepare engine" })).toBeDisabled();
    expect(screen.queryByRole("button", { name: "Download model and prepare engine" })).toBeNull();
});

it("imports an explicitly selected existing path without requesting a download", async () => {
    const fetcher = vi.fn(async (_url: string, _init?: RequestInit) => reply(status)); vi.stubGlobal("fetch", fetcher);
    render(<LocalModelSettings />, { initialEntries: ["/ui/config"] }); await screen.findByText("Not prepared");
    fireEvent.change(screen.getByLabelText("Existing GGUF file path"), { target: { value: "/models/already-downloaded.gguf" } });
    fireEvent.click(screen.getByRole("button", { name: "Verify file and prepare engine" }));
    await waitFor(() => expect(fetcher).toHaveBeenCalledTimes(2));
    const call = fetcher.mock.calls[1] as unknown as [string, RequestInit];
    expect(call[0]).toBe("/api/v1/local-model/prepare");
    expect(JSON.parse(String(call[1].body))).toEqual({ model_id: status.models[0]!.id, download: false, existing_path: "/models/already-downloaded.gguf" });
});

it("requires explicit download source and click and shows its size first", async () => {
    const fetcher = vi.fn(async (_url: string, _init?: RequestInit) => reply(status)); vi.stubGlobal("fetch", fetcher);
    render(<LocalModelSettings />, { initialEntries: ["/ui/config"] }); await screen.findByText("Not prepared");
    fireEvent.change(screen.getByLabelText("Local model source"), { target: { value: "download" } });
    expect(fetcher).toHaveBeenCalledTimes(1); expect(screen.getByText(/Downloads Qwen3.5-9B-Q5_K_M.gguf/)).toHaveTextContent("6.58 GB");
    fireEvent.click(screen.getByRole("button", { name: "Download model and prepare engine" }));
    await waitFor(() => expect(fetcher).toHaveBeenCalledTimes(2));
    const call = fetcher.mock.calls[1] as unknown as [string, RequestInit];
    expect(JSON.parse(String(call[1].body))).toEqual({ model_id: status.models[0]!.id, download: true });
});

it("prevents unloading while another request is active", async () => {
    vi.stubGlobal("fetch", vi.fn(async () => reply({ ...status, state: "ready", active_requests: 1 })));
    render(<LocalModelSettings />, { initialEntries: ["/ui/config"] }); expect(await screen.findByRole("button", { name: "Unload model from memory" })).toBeDisabled();
});

it("preserves external settings and mounts preparation only after explicitly selecting managed mode", async () => {
    const fetcher = vi.fn(async (_url: string, _init?: RequestInit) => reply(status)); vi.stubGlobal("fetch", fetcher); const save = vi.fn();
    render(<ConfigForm config={configFixture} onSave={save} submitError={null} isPending={false} />, { initialEntries: ["/ui/config"] });
    expect(fetcher).not.toHaveBeenCalled(); expect(screen.getByLabelText("LLM base URL")).toBeInTheDocument();
    fireEvent.change(screen.getByLabelText("Model execution mode"), { target: { value: "managed" } });
    await screen.findByText("Not prepared"); expect(screen.queryByLabelText("LLM base URL")).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Save Configuration" }));
    expect(save).toHaveBeenCalledWith({ expected_revision: configFixture.revision, llm: { mode: "managed" } });
    expect(fetcher.mock.calls.every(([, init]: unknown[]) => (init as RequestInit)?.method === "GET")).toBe(true);
});

it.each([
    { purpose: "chat" as const, message: "This reviewed engine currently supports macOS with Apple Silicon. Use an external server (local or cloud) on other platforms." },
    { purpose: "embeddings" as const, message: "Managed embeddings currently require macOS with Apple Silicon." },
])("explains unsupported $purpose without preparing a model", async ({ purpose, message }) => {
    const fetcher = vi.fn(async (_url: string, _init?: RequestInit) => reply({ ...status, supported: false }));
    vi.stubGlobal("fetch", fetcher);
    render(<LocalModelSettings purpose={purpose} />, { initialEntries: ["/ui/config"] });
    expect(await screen.findByText(message)).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Verify file and prepare engine" })).toBeDisabled();
    expect(fetcher).toHaveBeenCalledTimes(1);
    if (purpose === "embeddings") expect(screen.queryByText(/Use an external server/)).toBeNull();
});
