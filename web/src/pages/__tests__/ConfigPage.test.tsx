import { beforeEach, afterEach, it, expect, vi } from "vitest";
import { render, screen, fireEvent, waitFor, act } from "@/test/test-utils";
import ConfigPage from "@/pages/ConfigPage";
import { configFixture, runtimeSettingsFixture } from "@/test/config-fixtures";
import type { ConfigResponse, ConfigUpdateRequest } from "@/types/api";
const fetcher = vi.fn();
const reply = (data: unknown, status = 200) => ({ ok: status < 400, status, json: async () => data });
const apply = (saved: ConfigResponse, patch: ConfigUpdateRequest): ConfigResponse => {
    const { expected_revision: _revision, ...values } = patch;
    return { ...saved, ...values, revision: saved.revision + "-next", runtime: { ...saved.runtime, ...patch.runtime }, tls: { ...saved.tls, ...patch.tls }, cert_cache: { ...saved.cert_cache, ...patch.cert_cache }, llm: { ...saved.llm, ...patch.llm } };
};
beforeEach(() => { fetcher.mockReset().mockImplementation(async () => reply(configFixture)); vi.stubGlobal("fetch", fetcher); });
afterEach(() => vi.unstubAllGlobals());

// Real clients verify save feedback without contacting or installing a model.
it("retains a failed draft, clears stale feedback on edit and reports restart semantics after saving", async () => {
    let fail = true, stored = configFixture;
    fetcher.mockImplementation(async (_url: string, init?: RequestInit) => {
        if (_url.endsWith("/runtime")) return reply(runtimeSettingsFixture);
        if (init?.method !== "PUT") return reply(stored);
        if (fail) return reply({ error: "VALIDATION_FAILED", message: "Invalid config", request_id: "save-config-request", fields: [{ field: "llm.model", message: "Stored model name rejected" }] }, 400);
        stored = apply(stored, JSON.parse(String(init.body))); return reply({ message: "Configuration saved. Changes take effect on next restart." });
    });
    render(<ConfigPage />, { initialEntries: ["/ui/config"] });
    await screen.findByLabelText("LLM model");
    fireEvent.change(screen.getByLabelText("LLM model"), { target: { value: "local-draft:v1" } }); fireEvent.click(screen.getByRole("button", { name: "Save Configuration" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("save-config-request"); expect(screen.getByText("Stored model name rejected")).toBeInTheDocument(); expect(screen.getByLabelText("LLM model")).toHaveValue("local-draft:v1");
    await waitFor(() => expect(screen.getByLabelText("LLM model")).toBeEnabled());
    fail = false; fireEvent.change(screen.getByLabelText("LLM model"), { target: { value: "local-draft:v2" } });
    await waitFor(() => expect(screen.queryByRole("alert")).not.toBeInTheDocument());
    fireEvent.click(screen.getByRole("button", { name: "Save Configuration" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("Configuration saved. Changes take effect on next restart.");
    fireEvent.change(screen.getByLabelText("LLM base URL"), { target: { value: "http://127.0.0.1:18000" } });
    expect(screen.queryByText("Configuration saved. Changes take effect on next restart.")).not.toBeInTheDocument();
    const writes = fetcher.mock.calls.filter(([, init]) => init?.method === "PUT"); expect(writes).toHaveLength(2);
    expect(JSON.parse(String(writes[1]![1].body))).toEqual({ expected_revision: configFixture.revision, llm: { model: "local-draft:v2" } });
    expect(fetcher.mock.calls.every(([url]) => ["/api/v1/config", "/api/v1/config/runtime"].includes(url))).toBe(true);
});

it("locks a pending config write and never treats saving as a model connection", async () => {
    let finish: (response: unknown) => void = () => undefined;
    fetcher.mockImplementation(async (_url: string, init?: RequestInit) => _url.endsWith("/runtime") ? reply(runtimeSettingsFixture) : init?.method === "PUT" ? new Promise(resolve => { finish = resolve; }) : reply(configFixture));
    render(<ConfigPage />, { initialEntries: ["/ui/config"] }); await screen.findByLabelText("LLM model");
    fireEvent.change(screen.getByLabelText("LLM model"), { target: { value: "already-installed:v1" } }); fireEvent.click(screen.getByLabelText("Enable AI"));
    fireEvent.click(screen.getByRole("button", { name: "Save Configuration" }));
    await waitFor(() => expect(screen.getByLabelText("LLM provider")).toBeDisabled()); expect(screen.getByLabelText("LLM model")).toBeDisabled(); expect(screen.getByLabelText("LLM structured response format")).toBeDisabled();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    await act(async () => finish(reply({ message: "Saved" })));
    expect(await screen.findByRole("alert")).toHaveTextContent("next restart");
    expect(fetcher.mock.calls.filter(([, init]) => init?.method === "PUT")).toHaveLength(1);
    expect(fetcher.mock.calls.every(([url]) => ["/api/v1/config", "/api/v1/config/runtime"].includes(url))).toBe(true);
});

it("shows configuration load failures with their code and request ID and allows a read-only retry", async () => {
    fetcher.mockResolvedValueOnce(reply({ error: "CONFIG_READ_FAILED", message: "Configuration file cannot be read", request_id: "read-config-request" }, 500));
    render(<ConfigPage />, { initialEntries: ["/ui/config"] });
    const error = await screen.findByRole("alert"); expect(error).toHaveTextContent("CONFIG_READ_FAILED"); expect(error).toHaveTextContent("read-config-request");
    fireEvent.click(screen.getByRole("button", { name: "Retry configuration" })); await screen.findByLabelText("LLM provider");
    expect(fetcher.mock.calls.every(([, init]) => init?.method === "GET")).toBe(true);
});

// Settings reads and writes stay on the configuration API, including local-compatible providers.
it.each(["json_schema", "text"] as const)("persists %s through PUT and reload without calling or discovering a model", async response_format => {
    let stored: ConfigResponse = { ...configFixture, llm: { ...configFixture.llm, provider: "openai", model: "openai/gpt-oss-20b", base_url: "http://127.0.0.1:1234/v1", response_format: "json_object" } };
    fetcher.mockImplementation(async (_url: string, init?: RequestInit) => {
        if (_url.endsWith("/runtime")) return reply(runtimeSettingsFixture);
        if (init?.method !== "PUT") return reply(stored);
        stored = apply(stored, JSON.parse(String(init.body))); return reply({ message: "Configuration saved. Changes take effect on next restart." });
    });
    const view = render(<ConfigPage />, { initialEntries: ["/ui/config"] }); await screen.findByLabelText("LLM structured response format");
    fireEvent.change(screen.getByLabelText("LLM structured response format"), { target: { value: response_format } }); expect(fetcher.mock.calls.filter(([, init]) => init?.method === "PUT")).toHaveLength(0);
    fireEvent.click(screen.getByRole("button", { name: "Save Configuration" })); expect(await screen.findByRole("alert")).toHaveTextContent("next restart");
    expect(stored.llm).toMatchObject({ response_format, provider: "openai", model: "openai/gpt-oss-20b", base_url: "http://127.0.0.1:1234/v1", enabled: false });
    view.unmount(); render(<ConfigPage />, { initialEntries: ["/ui/config"] }); expect(await screen.findByLabelText("LLM structured response format")).toHaveValue(response_format);
    expect(fetcher.mock.calls.every(([url]) => ["/api/v1/config", "/api/v1/config/runtime"].includes(url))).toBe(true); expect(fetcher.mock.calls.filter(([, init]) => init?.method === "PUT")).toHaveLength(1);
});
