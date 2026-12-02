import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { render, screen, fireEvent, waitFor, within } from "@/test/test-utils";
import ConfigPage from "@/pages/ConfigPage";
import { getRuntimeSettings } from "@/api/config";
import { configFixture, runtimeSettingsFixture } from "@/test/config-fixtures";
import type { RuntimeSettings } from "@/types/api";

const fetcher = vi.fn();
const reply = (value: unknown, status = 200) => new Response(JSON.stringify(value), { status });
let saved = configFixture, runtime: RuntimeSettings = runtimeSettingsFixture;
beforeEach(() => {
    saved = structuredClone(configFixture); runtime = structuredClone(runtimeSettingsFixture);
    fetcher.mockReset().mockImplementation(async (url: string, init?: RequestInit) => {
        if (url.endsWith("/runtime")) return reply(runtime);
        if (init?.method === "PUT") {
            const { expected_revision: _expected, ...patch } = JSON.parse(String(init.body));
            saved = { ...saved, ...patch, revision: saved.revision + "-next", tls: { ...saved.tls, ...patch.tls }, cert_cache: { ...saved.cert_cache, ...patch.cert_cache }, llm: { ...saved.llm, ...patch.llm } };
            return reply({ message: "Saved" });
        }
        return reply(saved);
    });
    vi.stubGlobal("fetch", fetcher);
});
afterEach(() => vi.unstubAllGlobals());
async function showTable() {
    render(<ConfigPage />, { initialEntries: ["/ui/config"] });
    const summary = await screen.findByText(/Compare saved and running values/);
    fireEvent.click(summary);
    return screen.getByRole("table", { name: "Saved and running settings" });
}

describe("saved file and running configuration", () => {
    it("shows differing values, their source and startup fallback independently of the editor", async () => {
        runtime.fields = {
            workers: { effective: "12", source: "flag" },
            "llm.model": { effective: "overridden-model", source: "environment" },
            rps: { effective: "50", source: "environment", fallback: true },
            "tls.min_version": { effective: "1.2", source: "default" },
        };
        const table = await showTable();
        const workers = within(table).getByRole("row", { name: /Legacy workers/ });
        expect(workers).toHaveTextContent("8"); expect(workers).toHaveTextContent("12"); expect(workers).toHaveTextContent("Startup option"); expect(workers).toHaveTextContent("Different from file");
        expect(within(table).getByRole("row", { name: /LLM model/ })).toHaveTextContent("Environment variable");
        expect(within(table).getByRole("row", { name: /Legacy RPS/ })).toHaveTextContent("Default value used");
        expect(within(table).getByRole("row", { name: /Legacy RPS/ })).toHaveTextContent("Environment variable");
        expect(screen.getByLabelText("LLM model")).toHaveValue(configFixture.llm.model);
        expect(fetcher.mock.calls.every(([, init]) => init.method === "GET")).toBe(true);
    });
    it("withholds secrets even if a runtime response incorrectly supplies an unmasked value", async () => {
        saved = { ...saved, database_uri: "saved-secret-database", llm: { ...saved.llm, api_key: "saved-secret-key" } };
        runtime.fields = { database_uri: { effective: "runtime-secret-database", source: "flag" }, "llm.api_key": { effective: "runtime-secret-key", source: "environment" }, artifact_dir: { effective: "secret-copied-to-artifact-dir", source: "environment", redacted: true }, "llm.model": { effective: "secret-copied-to-model", source: "environment", redacted: true }, custom_secret: { effective: "other-runtime-secret", source: "file", redacted: true } };
        const table = await showTable();
        expect(within(table).getAllByText("Hidden")).toHaveLength(10);
        for (const secret of ["saved-secret-database", "saved-secret-key", "runtime-secret-database", "runtime-secret-key", "other-runtime-secret", "secret-copied-to-artifact-dir", "secret-copied-to-model"]) expect(table).not.toHaveTextContent(secret);
    });
    it("keeps startup observations fixed after editing and saving the file", async () => {
        const table = await showTable();
        fireEvent.change(screen.getByLabelText("LLM model"), { target: { value: "next-start-model" } });
        expect(table).not.toHaveTextContent("next-start-model");
        fireEvent.click(screen.getByRole("button", { name: "Save Configuration" }));
        await screen.findByText("Configuration saved. Changes take effect on next restart.");
        await waitFor(() => expect(within(table).getByRole("row", { name: /LLM model/ })).toHaveTextContent("next-start-model"));
        expect(within(table).getByRole("row", { name: /LLM model/ })).toHaveTextContent("openai/gpt-oss-20b");
        expect(within(table).getByRole("row", { name: /LLM model/ })).toHaveTextContent("Different from file");
        expect(fetcher.mock.calls.filter(([url]) => url.endsWith("/runtime"))).toHaveLength(1);
        expect(fetcher.mock.calls.filter(([, init]) => init.method === "PUT")).toHaveLength(1);
    });
    it("can refresh startup observations after a server restart without replacing a draft", async () => {
        const table = await showTable();
        fireEvent.change(screen.getByLabelText("LLM model"), { target: { value: "unsubmitted-draft" } });
        runtime = { ...runtime, fields: { ...runtime.fields, "llm.model": { effective: "restarted-model", source: "file" } } };
        fireEvent.click(screen.getByRole("button", { name: "Refresh running settings" }));
        await waitFor(() => expect(within(table).getByRole("row", { name: /LLM model/ })).toHaveTextContent("restarted-model"));
        expect(screen.getByLabelText("LLM model")).toHaveValue("unsubmitted-draft");
        expect(fetcher.mock.calls.every(([, init]) => init.method === "GET")).toBe(true);
    });
    it("keeps the running context fixed when a different loaded context is saved for restart", async () => {
        const table = await showTable();
        const contextRow = () => within(table).getByRole("row", { name: /LLM loaded context tokens/ });
        expect(contextRow()).toHaveTextContent("8192");
        fireEvent.change(screen.getByLabelText("LLM context tokens"), { target: { value: "16384" } });
        expect(contextRow()).not.toHaveTextContent("16384");
        fireEvent.click(screen.getByRole("button", { name: "Save Configuration" }));
        await screen.findByText("Configuration saved. Changes take effect on next restart.");
        await waitFor(() => expect(contextRow()).toHaveTextContent("16384"));
        expect(contextRow()).toHaveTextContent("8192");
        expect(contextRow()).toHaveTextContent("Different from file");
        const writes = fetcher.mock.calls.filter(([, init]) => init.method === "PUT");
        expect(writes).toHaveLength(1);
        expect(JSON.parse(String(writes[0]![1].body))).toEqual({ expected_revision: configFixture.revision, llm: { context_tokens: 16384 } });
        expect(fetcher.mock.calls.every(([url]) => url.startsWith("/api/v1/config"))).toBe(true);
    });
    it("keeps the editor usable after runtime 503 and offers a read-only retry", async () => {
        let unavailable = true;
        const handler = fetcher.getMockImplementation()!;
        fetcher.mockImplementation(async (url: string, init?: RequestInit) => url.endsWith("/runtime") && unavailable ? reply({ error: "UNAVAILABLE", message: "runtime settings are unavailable", request_id: "runtime-503" }, 503) : handler(url, init));
        render(<ConfigPage />, { initialEntries: ["/ui/config"] });
        expect(await screen.findByLabelText("LLM model")).toBeEnabled();
        await screen.findByText("Running settings are unavailable. The saved file remains editable.");
        expect(fetcher.mock.calls.filter(([url]) => url.endsWith("/runtime"))).toHaveLength(1);
        fireEvent.change(screen.getByLabelText("LLM model"), { target: { value: "draft-survives" } });
        unavailable = false; fireEvent.click(screen.getByRole("button", { name: "Retry running settings" }));
        await screen.findByText(/Compare saved and running values/);
        expect(screen.getByLabelText("LLM model")).toHaveValue("draft-survives");
        expect(fetcher.mock.calls.every(([, init]) => init.method === "GET")).toBe(true);
    });
    it.each([null, {}])("shows an empty runtime field map (%s) without disabling the editor", async fields => {
        runtime.fields = fields; render(<ConfigPage />, { initialEntries: ["/ui/config"] });
        await screen.findByText("No running settings were recorded. The saved file remains editable.");
        expect(screen.getByLabelText("LLM model")).toBeEnabled();
    });
    it.each([
        { fields: { workers: { effective: 8, source: "flag" } }, restart_required: true },
        { fields: { workers: { effective: "8", source: "unknown" } }, restart_required: true },
        { fields: [], restart_required: true },
        { fields: {}, restart_required: false },
    ])("rejects an invalid runtime receipt %#", async value => {
        fetcher.mockResolvedValue(reply(value));
        await expect(getRuntimeSettings()).rejects.toThrow("invalid runtime settings");
    });
});
