import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { useQueryClient, type QueryClient } from "@tanstack/react-query";
import { act, fireEvent, render, screen, waitFor } from "@/test/test-utils";
import ConfigPage from "../ConfigPage";
import { queryKeys } from "@/hooks/queries";
import { configFixture, runtimeSettingsFixture } from "@/test/config-fixtures";
import type { ConfigResponse, ConfigUpdateRequest } from "@/types/api";

const fetcher = vi.fn();
const reply = (value: unknown, status = 200) => new Response(JSON.stringify(value), { status });
let stored: ConfigResponse, readFailure: boolean, failAfterWrite: boolean, client: QueryClient;
const writes = () => fetcher.mock.calls.filter(([, init]) => init.method === "PUT").map(([, init]) => JSON.parse(String(init.body)) as ConfigUpdateRequest);
function Probe() { client = useQueryClient(); return <ConfigPage />; }
function show() { return render(<Probe />, { initialEntries: ["/ui/config"] }); }
const save = () => fireEvent.click(screen.getByRole("button", { name: "Save Configuration" }));
beforeEach(() => {
    stored = structuredClone(configFixture); readFailure = false; failAfterWrite = false;
    fetcher.mockReset().mockImplementation(async (url: string, init: RequestInit) => {
        if (url === "/api/v1/config/runtime") return reply(runtimeSettingsFixture);
        if (url !== "/api/v1/config") throw new Error("Unexpected endpoint");
        if (init.method === "GET") return readFailure ? reply({ error: "READ_FAILED", message: "Read unavailable", request_id: "config-read" }, 503) : reply(stored);
        const patch = JSON.parse(String(init.body)) as ConfigUpdateRequest;
        if (patch.expected_revision !== stored.revision) return reply({ error: "CONFIG_CHANGED", message: "The file changed", request_id: "config-conflict" }, 409);
        const { expected_revision: _expected, ...changed } = patch;
        stored = { ...stored, ...changed, revision: stored.revision + "-next", runtime: { ...stored.runtime, ...patch.runtime }, tls: { ...stored.tls, ...patch.tls }, cert_cache: { ...stored.cert_cache, ...patch.cert_cache }, llm: { ...stored.llm, ...patch.llm } };
        readFailure = failAfterWrite;
        return reply({ message: "Saved" });
    });
    vi.stubGlobal("fetch", fetcher);
});
afterEach(() => vi.unstubAllGlobals());

// Real clients must retain the original revision through background reads and conflicts.
it("preserves a draft on refetch and conflict, reloads explicitly, then safely saves twice", async () => {
    show(); await screen.findByLabelText("LLM model");
    fireEvent.change(screen.getByLabelText("LLM model"), { target: { value: "my-draft" } });
    stored = { ...stored, revision: "external-revision", runtime: { ...stored.runtime, max_workers: 23 }, llm: { ...stored.llm, model: "external-model" } };
    await act(async () => { await client.refetchQueries({ queryKey: queryKeys.config }); });
    expect(screen.getByLabelText("Process workers")).toHaveValue(configFixture.runtime.max_workers); expect(screen.getByLabelText("LLM model")).toHaveValue("my-draft");
    save(); await screen.findByText(/saved configuration changed \(CONFIG_CHANGED\)/);
    expect(writes()).toEqual([{ expected_revision: configFixture.revision, llm: { model: "my-draft" } }]);
    expect(stored.llm.model).toBe("external-model"); expect(screen.getByLabelText("LLM model")).toHaveValue("my-draft");
    fireEvent.click(screen.getByRole("button", { name: "Load latest configuration and discard draft" }));
    await waitFor(() => expect(screen.getByLabelText("LLM model")).toHaveValue("external-model"));
    expect(screen.getByLabelText("Process workers")).toHaveValue(23);
    fireEvent.change(screen.getByLabelText("LLM model"), { target: { value: "reviewed-model" } }); save();
    await screen.findByText("Configuration saved. Changes take effect on next restart.");
    expect(writes()[1]).toEqual({ expected_revision: "external-revision", llm: { model: "reviewed-model" } });
    expect(screen.getByRole("button", { name: "Save Configuration" })).toBeDisabled();
    fireEvent.change(screen.getByLabelText("Process RPS"), { target: { value: "77" } }); save();
    await waitFor(() => expect(writes()).toHaveLength(3));
    await screen.findByText("Configuration saved. Changes take effect on next restart.");
    expect(writes()[2]).toEqual({ expected_revision: "external-revision-next", runtime: { rps: 77 } });
    expect(stored.runtime.max_workers).toBe(23); expect(stored.llm.model).toBe("reviewed-model");
});

it("retains the draft through a failed background refetch", async () => {
    show(); await screen.findByLabelText("Process workers"); fireEvent.change(screen.getByLabelText("Process workers"), { target: { value: "13" } });
    readFailure = true; await act(async () => { await client.refetchQueries({ queryKey: queryKeys.config }); });
    expect(screen.getByLabelText("Process workers")).toHaveValue(13); expect(writes()).toHaveLength(0);
    readFailure = false; save(); await screen.findByText("Configuration saved. Changes take effect on next restart.");
    expect(writes()[0]).toEqual({ expected_revision: configFixture.revision, runtime: { max_workers: 13 } });
});

it("blocks another save after acknowledgement until a fresh revision can be read", async () => {
    failAfterWrite = true; show(); await screen.findByLabelText("Process workers");
    fireEvent.change(screen.getByLabelText("Process workers"), { target: { value: "14" } }); save();
    await screen.findByText(/configuration was saved, but its new revision could not be loaded/);
    expect(screen.getByLabelText("Process workers")).toHaveValue(14); expect(screen.getByRole("button", { name: "Save Configuration" })).toBeDisabled();
    fireEvent.change(screen.getByLabelText("Process RPS"), { target: { value: "72" } });
    fireEvent.submit(screen.getByRole("button", { name: "Save Configuration" }).closest("form")!); expect(writes()).toHaveLength(1);
    readFailure = false; failAfterWrite = false;
    fireEvent.click(screen.getByRole("button", { name: "Load latest configuration and discard draft" }));
    await waitFor(() => expect(screen.getByLabelText("Process RPS")).toHaveValue(configFixture.runtime.rps));
    fireEvent.change(screen.getByLabelText("Process RPS"), { target: { value: "73" } }); save();
    await screen.findByText("Configuration saved. Changes take effect on next restart.");
    expect(writes()[1]).toEqual({ expected_revision: configFixture.revision + "-next", runtime: { rps: 73 } });
});

it("does not turn a missing/empty read revision into an unversioned editor", async () => {
    fetcher.mockImplementation(async () => reply({ ...configFixture, revision: "" }));
    show(); await screen.findByRole("button", { name: "Retry configuration" });
    expect(screen.queryByLabelText("Process workers")).not.toBeInTheDocument(); expect(writes()).toHaveLength(0);
});
