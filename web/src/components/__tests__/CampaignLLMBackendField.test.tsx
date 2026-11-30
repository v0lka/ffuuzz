import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { fireEvent, render, screen } from "@/test/test-utils";
import { CampaignLLMBackendField } from "@/components/CampaignLLMBackendField";
import { listLLMBackends } from "@/api/llmBackends";
import { llmBackendFixtures } from "@/test/llm-mutation-fixtures";

const fetcher = vi.fn();
const reply = (value: unknown, status = 200) => ({ ok: status < 400, status, json: async () => value });
beforeEach(() => { fetcher.mockReset().mockResolvedValue(reply({ backends: llmBackendFixtures })); vi.stubGlobal("fetch", fetcher); });
afterEach(() => vi.unstubAllGlobals());

it("hides unsupported provider profiles and preserves a selected legacy profile with an error", async () => {
    fetcher.mockResolvedValue(reply({ backends: [...llmBackendFixtures, { id: "old-cloud", provider: "anthropic", model: "legacy-cloud", enabled: true }, { id: "old-ollama", provider: "ollama", model: "legacy-local", enabled: true }] }));
    const changed = vi.fn(); render(<CampaignLLMBackendField value="old-cloud" onChange={changed} />, { initialEntries: ["/ui"] });
    expect(await screen.findByRole("alert")).toHaveTextContent("not compatible with the configured model server");
    expect(screen.getByRole("combobox")).toHaveValue("old-cloud"); expect(screen.queryByRole("option", { name: /old-ollama|legacy-cloud|legacy-local/ })).toBeNull();
    expect(changed).not.toHaveBeenCalled(); expect(fetcher).toHaveBeenCalledOnce();
});

// Metadata reads never turn a configured provider into a claimed connection result.
it("loads server metadata without changing a legacy default or probing a provider", async () => {
    const onChange = vi.fn(); render(<CampaignLLMBackendField onChange={onChange} />, { initialEntries: ["/ui"] });
    await screen.findByRole("option", { name: /local-json/ });
    expect(screen.getByRole("combobox")).toHaveValue("default"); expect(onChange).not.toHaveBeenCalled();
    expect(screen.getByText(/Selected profile:/)).toHaveTextContent("Disabled in server configuration");
    expect(screen.getByText(/This list reads configuration/)).toHaveTextContent("does not test a model connection");
    fireEvent.change(screen.getByRole("combobox"), { target: { value: "local-json" } }); expect(onChange).toHaveBeenCalledExactlyOnceWith("local-json");
    expect(fetcher).toHaveBeenCalledTimes(1); expect(fetcher.mock.calls[0]![0]).toBe("/api/v1/llm/backends"); expect(fetcher.mock.calls[0]![1].method).toBe("GET");
});

it.each([undefined, "", "default", "saved-missing"])("preserves %j when an older server has no profile endpoint", async value => {
    fetcher.mockResolvedValue(reply({ error: "NOT_FOUND", message: "Endpoint unavailable", request_id: "profiles-old-server" }, 404));
    const onChange = vi.fn(); render(<CampaignLLMBackendField value={value} onChange={onChange} />, { initialEntries: ["/ui"] });
    expect(await screen.findByRole("alert")).toHaveTextContent("profiles-old-server");
    expect(screen.getByRole("combobox")).toHaveValue(value || "default"); expect(onChange).not.toHaveBeenCalled();
    expect(screen.queryByText(/Enabled in server configuration/)).not.toBeInTheDocument();
    expect(fetcher).toHaveBeenCalledTimes(1);
});

it("retains a saved disabled profile and allows an explicit return to global settings", async () => {
    const onChange = vi.fn(); render(<CampaignLLMBackendField value="disabled-profile" onChange={onChange} />, { initialEntries: ["/ui"] });
    await screen.findByRole("option", { name: /disabled-profile.*disabled/ });
    expect(screen.getByRole("combobox")).toHaveValue("disabled-profile"); expect(screen.getByRole("option", { name: /disabled-profile.*disabled/ })).toBeDisabled();
    expect(screen.getByText(/Selected profile:/)).toHaveTextContent("LLM tasks cannot run"); expect(onChange).not.toHaveBeenCalled();
    fireEvent.change(screen.getByRole("combobox"), { target: { value: "default" } }); expect(onChange).toHaveBeenCalledExactlyOnceWith("");
});

it("retries a failed metadata read only on explicit reload", async () => {
    fetcher.mockResolvedValueOnce(reply({ error: "UNAVAILABLE", message: "Profiles unavailable", request_id: "profiles-read" }, 503));
    render(<CampaignLLMBackendField value="local-json" onChange={vi.fn()} />, { initialEntries: ["/ui"] }); await screen.findByRole("alert");
    expect(fetcher).toHaveBeenCalledTimes(1); fireEvent.click(screen.getByRole("button", { name: "Reload LLM profiles" }));
    await screen.findByText(/Selected profile: local-json/); expect(fetcher).toHaveBeenCalledTimes(2);
    expect(fetcher.mock.calls.every(([url, init]) => url === "/api/v1/llm/backends" && init.method === "GET")).toBe(true);
});

it("keeps only public metadata and rejects malformed profile responses", async () => {
    fetcher.mockResolvedValueOnce(reply({ backends: [{ ...llmBackendFixtures[1], base_url: "https://private.invalid", api_key: "private-test-key" }] }));
    expect(await listLLMBackends()).toEqual([llmBackendFixtures[1]]);
    fetcher.mockResolvedValueOnce(reply({ backends: [{ id: "broken", enabled: true }] })); await expect(listLLMBackends()).rejects.toThrow("invalid LLM profile metadata");
});
