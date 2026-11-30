import { it, expect, vi } from "vitest";
import { render, screen, fireEvent } from "@/test/test-utils";
import ConfigForm from "@/components/ConfigForm";
import { ApiClientError } from "@/api/client";
import { configFixture } from "@/test/config-fixtures";
import type { LLMConfigResponse } from "@/types/api";

it("removes a saved key only through the explicit staged action and Save", () => {
    const onSave = vi.fn(), onEdit = vi.fn();
    render(<ConfigForm config={{ ...configFixture, llm: { ...configFixture.llm, api_key: "********" } }} isPending={false} submitError={null} onSave={onSave} onEdit={onEdit} />, { initialEntries: ["/ui"] });
    fireEvent.click(screen.getByRole("button", { name: "Remove saved key" }));
    expect(onSave).not.toHaveBeenCalled(); expect(onEdit).toHaveBeenCalledOnce();
    expect(screen.getByLabelText("LLM API key")).toBeDisabled();
    expect(screen.getByRole("status")).toHaveTextContent("after restart");
    fireEvent.click(screen.getByRole("button", { name: "Save Configuration" }));
    expect(onSave).toHaveBeenCalledExactlyOnceWith({ expected_revision: configFixture.revision, llm: { api_key: "" } });
});

it("can cancel key removal and keeps the blank-input rule for unrelated edits", () => {
    const onSave = vi.fn();
    render(<ConfigForm config={{ ...configFixture, llm: { ...configFixture.llm, api_key: "********" } }} isPending={false} submitError={null} onSave={onSave} />, { initialEntries: ["/ui"] });
    fireEvent.click(screen.getByRole("button", { name: "Remove saved key" }));
    fireEvent.click(screen.getByRole("button", { name: "Cancel key removal" }));
    expect(screen.getByRole("button", { name: "Save Configuration" })).toBeDisabled();
    fireEvent.change(screen.getByLabelText("LLM API key"), { target: { value: "temporary-replacement" } });
    fireEvent.change(screen.getByLabelText("LLM API key"), { target: { value: "" } });
    fireEvent.change(screen.getByLabelText("LLM model"), { target: { value: "changed-model" } });
    fireEvent.click(screen.getByRole("button", { name: "Save Configuration" }));
    expect(onSave).toHaveBeenCalledExactlyOnceWith({ expected_revision: configFixture.revision, llm: { model: "changed-model" } });
});

it("offers local server connections and displays structured server field validation", () => {
    const error = new ApiClientError(400, { error: "VALIDATION_FAILED", message: "Invalid configuration", request_id: "config-validation", fields: [{ field: "llm.provider", message: "Provider setting rejected" }] });
    render(<ConfigForm config={configFixture} isPending={false} submitError={error} onSave={vi.fn()} />, { initialEntries: ["/ui"] });
    expect(screen.getByRole("option", { name: "OpenAI-compatible server" })).toHaveValue("openai");
    expect(screen.queryByRole("option", { name: /Ollama|Anthropic|Claude|OpenAI \(GPT\)/ })).toBeNull();
    expect(screen.getByText("Provider setting rejected")).toBeInTheDocument(); expect(screen.getByRole("alert")).toHaveTextContent("config-validation");
});

it("keeps local server model and endpoint drafts with an optional key", () => {
    const onSave = vi.fn(); render(<ConfigForm config={configFixture} isPending={false} submitError={null} onSave={onSave} />, { initialEntries: ["/ui"] });
    expect(screen.getByLabelText("LLM base URL")).toHaveAttribute("placeholder", "http://127.0.0.1:1234/v1");
    expect(screen.getByLabelText("LLM model")).toHaveAttribute("placeholder", "openai/gpt-oss-20b");
    expect(screen.getByLabelText("LLM API key")).toHaveAttribute("placeholder", "Optional API key");
    fireEvent.click(screen.getByRole("button", { name: "Save Configuration" }));
    expect(onSave).not.toHaveBeenCalled();
});

it("requires a loaded model when enabled and permits any local model identifier without a key", () => {
    const onSave = vi.fn(); render(<ConfigForm config={{ ...configFixture, llm: { ...configFixture.llm, model: "" } }} isPending={false} submitError={null} onSave={onSave} />, { initialEntries: ["/ui"] });
    fireEvent.click(screen.getByLabelText("Enable AI"));
    expect(screen.getByText("Enter the model identifier expected by your provider.")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Save Configuration" })).toBeDisabled();
    fireEvent.change(screen.getByLabelText("LLM model"), { target: { value: "my-local-model:custom-v2" } });
    fireEvent.click(screen.getByRole("button", { name: "Save Configuration" }));
    expect(onSave.mock.calls[0]![0]).toEqual({ expected_revision: configFixture.revision, llm: { enabled: true, model: "my-local-model:custom-v2" } });
});

it.each(["model with spaces", "x".repeat(257), "ф".repeat(129)])("rejects enabled model names outside startup limits (%#)", model => {
    const onSave = vi.fn();
    render(<ConfigForm config={{ ...configFixture, llm: { ...configFixture.llm, enabled: true } }} isPending={false} submitError={null} onSave={onSave} />, { initialEntries: ["/ui"] });
    fireEvent.change(screen.getByLabelText("LLM model"), { target: { value: model } });
    expect(screen.getByLabelText("LLM model")).toHaveAttribute("aria-invalid", "true");
    expect(screen.getByText(/without whitespace or control characters, at most 256 UTF-8 bytes/)).toBeInTheDocument();
    fireEvent.submit(screen.getByRole("button", { name: "Save Configuration" }).closest("form")!); expect(onSave).not.toHaveBeenCalled();
});

it("preserves an unsupported saved provider and external endpoint until explicitly repaired", () => {
    const onSave = vi.fn(); render(<ConfigForm config={{ ...configFixture, llm: { ...configFixture.llm, provider: "anthropic", base_url: "https://api.example.test/v1", model: "saved-model" } }} isPending={false} submitError={null} onSave={onSave} />, { initialEntries: ["/ui"] });
    expect(screen.getByLabelText("LLM provider")).toHaveValue("anthropic"); expect(screen.getByLabelText("LLM base URL")).toHaveValue("https://api.example.test/v1");
    expect(screen.getByRole("button", { name: "Save Configuration" })).toBeDisabled();
    fireEvent.submit(screen.getByRole("button", { name: "Save Configuration" }).closest("form")!); expect(onSave).not.toHaveBeenCalled();
    fireEvent.change(screen.getByLabelText("LLM provider"), { target: { value: "openai" } });
    expect(screen.getByRole("button", { name: "Save Configuration" })).toBeEnabled();
    fireEvent.click(screen.getByRole("button", { name: "Save Configuration" }));
    expect(onSave.mock.calls[0]![0].llm).toEqual({ provider: "openai" });
});

it("shows root address errors beside the fields and marks their inputs invalid", () => {
    const error = new ApiClientError(400, { error: "VALIDATION_FAILED", message: "Invalid configuration", request_id: "listener-config-request", fields: [{ field: "api_address", message: "Network API requires TLS" }, { field: "proxy_address", message: "Proxy access rejected" }] });
    render(<ConfigForm config={configFixture} isPending={false} submitError={error} onSave={vi.fn()} />, { initialEntries: ["/ui"] });
    expect(screen.getByText("Network API requires TLS")).toBeInTheDocument();
    expect(screen.getByText("Proxy access rejected")).toBeInTheDocument();
    expect(screen.getByLabelText("API Address")).toHaveAttribute("aria-invalid", "true");
    expect(screen.getByLabelText("Proxy Address")).toHaveAttribute("aria-invalid", "true");
    expect(screen.getByRole("alert")).toHaveTextContent("listener-config-request");
});

it("maps model and connection errors to their fields while preserving the draft and request ID", () => {
    const error = new ApiClientError(400, { error: "VALIDATION_FAILED", message: "Invalid configuration", request_id: "model-config-request", fields: [{ field: "llm.model", message: "Model setting rejected" }, { field: "llm.base_url", message: "Endpoint setting rejected" }] });
    render(<ConfigForm config={{ ...configFixture, llm: { ...configFixture.llm, model: "private-draft" } }} isPending={false} submitError={error} onSave={vi.fn()} />, { initialEntries: ["/ui"] });
    expect(screen.getByText("Model setting rejected")).toBeInTheDocument(); expect(screen.getByText("Endpoint setting rejected")).toBeInTheDocument();
    expect(screen.getByLabelText("LLM model")).toHaveAttribute("aria-invalid", "true"); expect(screen.getByLabelText("LLM base URL")).toHaveAttribute("aria-invalid", "true");
    expect(screen.getByLabelText("LLM model")).toHaveValue("private-draft"); expect(screen.getByRole("alert")).toHaveTextContent("model-config-request");
});

// Optional format updates preserve old settings until the user makes an explicit selection.
it("shows the default for a legacy missing response format without silently writing it", () => {
    const onSave = vi.fn(); render(<ConfigForm config={configFixture} isPending={false} submitError={null} onSave={onSave} />, { initialEntries: ["/ui"] });
    expect(screen.getByRole("combobox", { name: "LLM structured response format" })).toHaveValue("text");
    fireEvent.change(screen.getByLabelText("Process workers"), { target: { value: "9" } });
    fireEvent.click(screen.getByRole("button", { name: "Save Configuration" })); expect(onSave.mock.calls[0]![0]).toEqual({ expected_revision: configFixture.revision, runtime: { max_workers: 9 } });
});

it.each(["json_object", "json_schema", "text", ""] as const)("retains the saved response format %j, including an explicit empty default reset", response_format => {
    const onSave = vi.fn(); render(<ConfigForm config={{ ...configFixture, llm: { ...configFixture.llm, response_format } }} isPending={false} submitError={null} onSave={onSave} />, { initialEntries: ["/ui"] });
    expect(screen.getByRole("combobox", { name: "LLM structured response format" })).toHaveValue(response_format || "text");
    fireEvent.change(screen.getByLabelText("Process workers"), { target: { value: "9" } });
    fireEvent.click(screen.getByRole("button", { name: "Save Configuration" })); expect(onSave.mock.calls[0]![0]).not.toHaveProperty("llm");
});

it.each(["json_schema", "text"] as const)("saves %s only by selection and preserves the provider, local endpoint and model draft", response_format => {
    const onSave = vi.fn(); const llm: LLMConfigResponse = { ...configFixture.llm, provider: "openai", base_url: "http://127.0.0.1:1234/v1", model: "openai/gpt-oss-20b" };
    render(<ConfigForm config={{ ...configFixture, llm }} isPending={false} submitError={null} onSave={onSave} />, { initialEntries: ["/ui"] });
    expect(screen.getByText(/JSON by instruction is the local default/)).toHaveTextContent("strict local JSON validation");
    fireEvent.change(screen.getByLabelText("LLM structured response format"), { target: { value: response_format } }); expect(onSave).not.toHaveBeenCalled();
    fireEvent.change(screen.getByLabelText("LLM provider"), { target: { value: "openai" } }); fireEvent.click(screen.getByRole("button", { name: "Save Configuration" }));
    expect(onSave.mock.calls[0]![0].llm).toEqual({ response_format });
});

it("can explicitly restore JSON object after a saved strict-schema selection", () => {
    const onSave = vi.fn(); render(<ConfigForm config={{ ...configFixture, llm: { ...configFixture.llm, response_format: "json_schema" } }} isPending={false} submitError={null} onSave={onSave} />, { initialEntries: ["/ui"] });
    fireEvent.change(screen.getByLabelText("LLM structured response format"), { target: { value: "json_object" } }); fireEvent.click(screen.getByRole("button", { name: "Save Configuration" }));
    expect(onSave.mock.calls[0]![0].llm.response_format).toBe("json_object");
});

it("keeps an invalid received response format unsaved even when LLM is disabled", () => {
    const onSave = vi.fn(); const llm = { ...configFixture.llm, response_format: "yaml" } as unknown as LLMConfigResponse;
    render(<ConfigForm config={{ ...configFixture, llm }} isPending={false} submitError={null} onSave={onSave} />, { initialEntries: ["/ui"] });
    expect(screen.getByRole("button", { name: "Save Configuration" })).toBeDisabled();
    fireEvent.submit(screen.getByRole("button", { name: "Save Configuration" }).closest("form")!); expect(onSave).not.toHaveBeenCalled();
    fireEvent.change(screen.getByLabelText("LLM structured response format"), { target: { value: "json_schema" } }); expect(screen.getByRole("button", { name: "Save Configuration" })).toBeEnabled();
});

it("shows response-format validation and request identity without changing the selected draft", () => {
    const error = new ApiClientError(400, { error: "VALIDATION_FAILED", message: "Invalid configuration", request_id: "format-config-request", fields: [{ field: "llm.response_format", message: "Response format rejected" }] });
    render(<ConfigForm config={{ ...configFixture, llm: { ...configFixture.llm, response_format: "json_schema" } }} isPending={false} submitError={error} onSave={vi.fn()} />, { initialEntries: ["/ui"] });
    expect(screen.getByLabelText("LLM structured response format")).toHaveValue("json_schema"); expect(screen.getByLabelText("LLM structured response format")).toHaveAttribute("aria-invalid", "true"); expect(screen.getByText("Response format rejected")).toBeInTheDocument(); expect(screen.getByRole("alert")).toHaveTextContent("format-config-request");
});

it("saves an explicitly chosen loaded context without adjusting output tokens or contacting a model", () => {
    const onSave = vi.fn();
    render(<ConfigForm config={configFixture} isPending={false} submitError={null} onSave={onSave} />, { initialEntries: ["/ui"] });
    expect(screen.getByLabelText("LLM context tokens")).toHaveValue(8192);
    expect(screen.getByText(/Match the context window supported by your selected model/)).toHaveTextContent("does not resize the model or increase it automatically");
    fireEvent.change(screen.getByLabelText("LLM context tokens"), { target: { value: "16384" } });
    expect(screen.getByLabelText("LLM Max Tokens")).toHaveValue(configFixture.llm.max_tokens);
    expect(onSave).not.toHaveBeenCalled();
    fireEvent.click(screen.getByRole("button", { name: "Save Configuration" }));
    expect(onSave).toHaveBeenCalledExactlyOnceWith({ expected_revision: configFixture.revision, llm: { context_tokens: 16384 } });
});

it.each(["0", "-1", "2000001", "8192.5", "1024"])("blocks invalid loaded context %s before submission without clamping it", value => {
    const onSave = vi.fn();
    render(<ConfigForm config={configFixture} isPending={false} submitError={null} onSave={onSave} />, { initialEntries: ["/ui"] });
    fireEvent.change(screen.getByLabelText("LLM context tokens"), { target: { value } });
    expect(screen.getByLabelText("LLM context tokens")).toHaveValue(Number(value));
    expect(screen.getByLabelText("LLM context tokens")).toHaveAttribute("aria-invalid", "true");
    expect(screen.getByRole("button", { name: "Save Configuration" })).toBeDisabled();
    fireEvent.submit(screen.getByRole("button", { name: "Save Configuration" }).closest("form")!);
    expect(onSave).not.toHaveBeenCalled();
});

it("requires the user to resolve an output limit that reaches the saved context", () => {
    const onSave = vi.fn();
    render(<ConfigForm config={configFixture} isPending={false} submitError={null} onSave={onSave} />, { initialEntries: ["/ui"] });
    fireEvent.change(screen.getByLabelText("LLM Max Tokens"), { target: { value: "8192" } });
    expect(screen.getByLabelText("LLM context tokens")).toHaveValue(8192);
    expect(screen.getByLabelText("LLM context tokens")).toHaveAttribute("aria-invalid", "true");
    fireEvent.submit(screen.getByRole("button", { name: "Save Configuration" }).closest("form")!);
    expect(onSave).not.toHaveBeenCalled();
    fireEvent.change(screen.getByLabelText("LLM context tokens"), { target: { value: "16384" } });
    fireEvent.click(screen.getByRole("button", { name: "Save Configuration" }));
    expect(onSave).toHaveBeenCalledExactlyOnceWith({ expected_revision: configFixture.revision, llm: { max_tokens: 8192, context_tokens: 16384 } });
});

it("maps a server context error to its unchanged draft and request identity", () => {
    const error = new ApiClientError(400, { error: "VALIDATION_FAILED", message: "Invalid configuration", request_id: "context-config-request", fields: [{ field: "llm.context_tokens", message: "Loaded context setting rejected" }] });
    render(<ConfigForm config={configFixture} isPending={false} submitError={error} onSave={vi.fn()} />, { initialEntries: ["/ui"] });
    expect(screen.getByLabelText("LLM context tokens")).toHaveValue(8192);
    expect(screen.getByLabelText("LLM context tokens")).toHaveAttribute("aria-invalid", "true");
    expect(screen.getByText("Loaded context setting rejected")).toBeInTheDocument();
    expect(screen.getByRole("alert")).toHaveTextContent("context-config-request");
});

it("requires an explicit exact-context selection and saves only that connection leaf", () => {
    const onSave = vi.fn();
    render(<ConfigForm config={configFixture} isPending={false} submitError={null} onSave={onSave} />, { initialEntries: ["/ui"] });
    expect(screen.getByLabelText("LLM context preflight")).toHaveValue("estimate");
    expect(screen.getByText(/Exact checking requires a compatible llama.cpp server/)).toHaveTextContent("an unavailable check stops the call without switching to estimates");
    fireEvent.change(screen.getByLabelText("LLM context preflight"), { target: { value: "llama_cpp" } });
    expect(onSave).not.toHaveBeenCalled();
    fireEvent.click(screen.getByRole("button", { name: "Save Configuration" }));
    expect(onSave).toHaveBeenCalledExactlyOnceWith({ expected_revision: configFixture.revision, llm: { context_preflight: "llama_cpp" } });
});

it("retains exact checking until the user selects the estimated default", () => {
    const onSave = vi.fn();
    render(<ConfigForm config={{ ...configFixture, llm: { ...configFixture.llm, context_preflight: "llama_cpp" } }} isPending={false} submitError={null} onSave={onSave} />, { initialEntries: ["/ui"] });
    expect(screen.getByLabelText("LLM context preflight")).toHaveValue("llama_cpp");
    fireEvent.change(screen.getByLabelText("LLM context preflight"), { target: { value: "estimate" } });
    fireEvent.click(screen.getByRole("button", { name: "Save Configuration" }));
    expect(onSave).toHaveBeenCalledExactlyOnceWith({ expected_revision: configFixture.revision, llm: { context_preflight: "estimate" } });
});
