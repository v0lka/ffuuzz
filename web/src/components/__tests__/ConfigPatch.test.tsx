import { expect, it, vi } from "vitest";
import { fireEvent, render, screen } from "@/test/test-utils";
import ConfigForm from "../ConfigForm";
import { configFixture } from "@/test/config-fixtures";
import { configPatch } from "@/utils/configPatch";

it("edits the real process caps without sending legacy scalar values", () => {
    const onSave = vi.fn();
    render(<ConfigForm config={configFixture} isPending={false} submitError={null} onSave={onSave} />, { initialEntries: ["/ui"] });
    expect(screen.getByLabelText("Process workers")).toHaveValue(32);
    expect(screen.getByLabelText("Process RPS")).toHaveValue(200);
    fireEvent.change(screen.getByLabelText("Process workers"), { target: { value: "1" } });
    fireEvent.change(screen.getByLabelText("Process RPS"), { target: { value: "2" } });
    fireEvent.click(screen.getByRole("button", { name: "Save Configuration" }));
    expect(onSave).toHaveBeenCalledExactlyOnceWith({ expected_revision: configFixture.revision, runtime: { max_workers: 1, rps: 2 } });
});

it.each([["Process workers", "1025"], ["Process RPS", "100001"], ["Process RPS", "0"]])("blocks invalid %s before submission", (label, value) => {
    const onSave = vi.fn();
    render(<ConfigForm config={configFixture} isPending={false} submitError={null} onSave={onSave} />, { initialEntries: ["/ui"] });
    fireEvent.change(screen.getByLabelText(label!), { target: { value } });
    fireEvent.submit(screen.getByRole("button", { name: "Save Configuration" }).closest("form")!);
    expect(onSave).not.toHaveBeenCalled();
    expect(screen.getByLabelText(label!)).toHaveAttribute("aria-invalid", "true");
});

// Unchanged literal references must never be sent back as newly assigned literals.
it("sends only a changed scalar with the pinned revision, preserving untouched literal references", () => {
    const onSave = vi.fn(); const config = { ...configFixture, database_uri: "${DATABASE_REFERENCE}", artifact_dir: "${ARTIFACT_REFERENCE}" };
    render(<ConfigForm config={config} isPending={false} submitError={null} onSave={onSave} />, { initialEntries: ["/ui"] });
    fireEvent.change(screen.getByLabelText("Process workers"), { target: { value: "12" } }); fireEvent.click(screen.getByRole("button", { name: "Save Configuration" }));
    expect(onSave).toHaveBeenCalledExactlyOnceWith({ expected_revision: config.revision, runtime: { max_workers: 12 } });
});

// Field descriptions must preserve empty text, duration references and the pinned revision.
it("patches described text fields and returns to a no-op when their edits are reverted", () => {
    const onSave = vi.fn(); const config = { ...configFixture, req_timeout: "${REQUEST_TIMEOUT}", shutdown_timeout: "${SHUTDOWN_TIMEOUT}" };
    const view = render(<ConfigForm config={config} isPending={false} submitError={null} onSave={onSave} />, { initialEntries: ["/ui"] });
    fireEvent.change(screen.getByLabelText("API Address"), { target: { value: "" } });
    fireEvent.change(screen.getByLabelText("Proxy Address"), { target: { value: "127.0.0.1:9080" } });
    fireEvent.change(screen.getByLabelText("Shutdown Timeout"), { target: { value: "1m30s" } });
    view.rerender(<ConfigForm config={{ ...config, revision: "newer-revision", proxy_address: ":9999" }} isPending={false} submitError={null} onSave={onSave} />);
    fireEvent.click(screen.getByRole("button", { name: "Save Configuration" }));
    expect(onSave).toHaveBeenCalledExactlyOnceWith({ expected_revision: config.revision, api_address: "", proxy_address: "127.0.0.1:9080", shutdown_timeout: "1m30s" });
    for (const [label, value] of [["API Address", config.api_address], ["Proxy Address", config.proxy_address], ["Shutdown Timeout", config.shutdown_timeout]]) {
        fireEvent.change(screen.getByLabelText(label!), { target: { value } });
    }
    expect(screen.getByRole("button", { name: "Save Configuration" })).toBeDisabled();
});

it("keeps nested omission, false, zero and empty independent", () => {
    const onSave = vi.fn();
    render(<ConfigForm config={configFixture} isPending={false} submitError={null} onSave={onSave} />, { initialEntries: ["/ui"] });
    fireEvent.click(screen.getByLabelText("Memory Only"));
    fireEvent.change(screen.getByLabelText("Max Cache Entries"), { target: { value: "0" } }); fireEvent.blur(screen.getByLabelText("Max Cache Entries"));
    fireEvent.change(screen.getByLabelText("Cert Directory"), { target: { value: "" } });
    fireEvent.change(screen.getByLabelText("LLM Max Tokens"), { target: { value: "0" } }); fireEvent.blur(screen.getByLabelText("LLM Max Tokens"));
    fireEvent.change(screen.getByLabelText("LLM Timeout"), { target: { value: "" } });
    fireEvent.click(screen.getByRole("button", { name: "Save Configuration" }));
    expect(onSave).toHaveBeenCalledExactlyOnceWith({ expected_revision: configFixture.revision, cert_cache: { max_entries: 0, memory_only: false, cert_dir: "" }, llm: { max_tokens: 0, timeout: "" } });
});

it("does not echo or clear a masked key when its input stays empty", () => {
    const onSave = vi.fn(); const config = { ...configFixture, llm: { ...configFixture.llm, api_key: "••••••••" } };
    render(<ConfigForm config={config} isPending={false} submitError={null} onSave={onSave} />, { initialEntries: ["/ui"] });
    fireEvent.change(screen.getByLabelText("LLM model"), { target: { value: "local-model" } }); fireEvent.click(screen.getByRole("button", { name: "Save Configuration" }));
    expect(onSave.mock.calls[0]![0]).toEqual({ expected_revision: config.revision, llm: { model: "local-model" } });
    fireEvent.change(screen.getByLabelText("LLM API key"), { target: { value: "replacement-test-key" } }); fireEvent.click(screen.getByRole("button", { name: "Save Configuration" }));
    expect(onSave.mock.calls[1]![0].llm.api_key).toBe("replacement-test-key");
    fireEvent.change(screen.getByLabelText("LLM API key"), { target: { value: "" } }); fireEvent.click(screen.getByRole("button", { name: "Save Configuration" }));
    expect(onSave.mock.calls[2]![0].llm).not.toHaveProperty("api_key");
});

it("pins the original baseline and key state even if form props are refetched", () => {
    const onSave = vi.fn(); const view = render(<ConfigForm config={configFixture} isPending={false} submitError={null} onSave={onSave} />, { initialEntries: ["/ui"] });
    fireEvent.change(screen.getByLabelText("Process workers"), { target: { value: "12" } });
    view.rerender(<ConfigForm config={{ ...configFixture, revision: "newer-revision", runtime: { ...configFixture.runtime, max_workers: 20 }, llm: { ...configFixture.llm, api_key: "••••••••" } }} isPending={false} submitError={null} onSave={onSave} />);
    expect(screen.getByLabelText("Process workers")).toHaveValue(12); expect(screen.getByLabelText("LLM API key")).toHaveAttribute("placeholder", "Optional API key");
    fireEvent.click(screen.getByRole("button", { name: "Save Configuration" }));
    expect(onSave).toHaveBeenCalledExactlyOnceWith({ expected_revision: configFixture.revision, runtime: { max_workers: 12 } });
});

it("does not send no-op drafts or undefined leaf values", () => {
    expect(configPatch(configFixture, { workers: undefined, llm: { timeout: configFixture.llm.timeout, api_key: "" }, tls: {} })).toEqual({ expected_revision: configFixture.revision });
    const onSave = vi.fn(); render(<ConfigForm config={configFixture} isPending={false} submitError={null} onSave={onSave} />, { initialEntries: ["/ui"] });
    fireEvent.change(screen.getByLabelText("Process workers"), { target: { value: "9" } }); fireEvent.change(screen.getByLabelText("Process workers"), { target: { value: String(configFixture.runtime.max_workers) } });
    fireEvent.submit(screen.getByRole("button", { name: "Save Configuration" }).closest("form")!); expect(onSave).not.toHaveBeenCalled();
});

it("merges draft leaf edits without mutating the baseline or persisting replacement secrets", () => {
    const onSave = vi.fn(), stored = vi.spyOn(Storage.prototype, "setItem");
    const config = { ...configFixture, future: { opaque: true }, tls: Object.freeze({ ...configFixture.tls }), llm: { ...configFixture.llm, api_key: "••••••••" } };
    const before = structuredClone(config);
    try {
        render(<ConfigForm config={config} isPending={false} submitError={null} onSave={onSave} />, { initialEntries: ["/ui"] });
        fireEvent.change(screen.getByLabelText("Handshake Timeout"), { target: { value: "2s" } });
        fireEvent.click(screen.getByLabelText("Disable Session Tickets"));
        fireEvent.change(screen.getByLabelText("LLM API key"), { target: { value: "new-memory-only-key" } });
        fireEvent.click(screen.getByRole("button", { name: "Save Configuration" }));
        expect(onSave).toHaveBeenCalledExactlyOnceWith({ expected_revision: config.revision, tls: { handshake_timeout: "2s", disable_session_tickets: !config.tls.disable_session_tickets }, llm: { api_key: "new-memory-only-key" } });
        expect(config).toEqual(before); expect(stored).not.toHaveBeenCalled();
    } finally { stored.mockRestore(); }
});

it("allows unrelated edits while saved model, URL and duration references remain untouched", () => {
    const onSave = vi.fn(); const config = { ...configFixture, req_timeout: "${REQUEST_TIMEOUT}",
        llm: { ...configFixture.llm, enabled: true, model: "${SAVED_MODEL}", base_url: "${SAVED_URL}", timeout: "${SAVED_TIMEOUT}" } };
    render(<ConfigForm config={config} isPending={false} submitError={null} onSave={onSave} />, { initialEntries: ["/ui"] });
    fireEvent.change(screen.getByLabelText("Process workers"), { target: { value: "12" } }); fireEvent.click(screen.getByRole("button", { name: "Save Configuration" }));
    expect(onSave).toHaveBeenCalledExactlyOnceWith({ expected_revision: config.revision, runtime: { max_workers: 12 } });
    fireEvent.change(screen.getByLabelText("LLM base URL"), { target: { value: "${NEW_URL}" } });
    expect(screen.getByLabelText("LLM base URL")).toHaveAttribute("aria-invalid", "true");
    fireEvent.submit(screen.getByRole("button", { name: "Save Configuration" }).closest("form")!); expect(onSave).toHaveBeenCalledTimes(1);
});

it("validates activation dependencies and newly edited model names", () => {
    const onSave = vi.fn(); render(<ConfigForm config={{ ...configFixture, llm: { ...configFixture.llm, model: "" } }} isPending={false} submitError={null} onSave={onSave} />, { initialEntries: ["/ui"] });
    fireEvent.click(screen.getByLabelText("Enable AI"));
    expect(screen.getByLabelText("LLM model")).toHaveAttribute("aria-invalid", "true");
    fireEvent.change(screen.getByLabelText("LLM model"), { target: { value: "invalid model name" } });
    fireEvent.submit(screen.getByRole("button", { name: "Save Configuration" }).closest("form")!); expect(onSave).not.toHaveBeenCalled();
    fireEvent.change(screen.getByLabelText("LLM model"), { target: { value: "valid-model" } });
    fireEvent.change(screen.getByLabelText("LLM Timeout"), { target: { value: "10m1ns" } });
    expect(screen.getByLabelText("LLM Timeout")).toHaveAttribute("aria-invalid", "true");
    fireEvent.change(screen.getByLabelText("LLM Timeout"), { target: { value: "1m30s" } });
    fireEvent.click(screen.getByRole("button", { name: "Save Configuration" }));
    expect(onSave).toHaveBeenCalledExactlyOnceWith({ expected_revision: configFixture.revision, llm: { enabled: true, model: "valid-model", timeout: "1m30s" } });
});

it.each(["1m30s", ".5s", "1.s", "1μs", "9223372036854775807ns"])("submits the exact Go duration string %s", value => {
    const onSave = vi.fn(); render(<ConfigForm config={configFixture} isPending={false} submitError={null} onSave={onSave} />, { initialEntries: ["/ui"] });
    fireEvent.change(screen.getByLabelText("Request Timeout"), { target: { value } }); fireEvent.click(screen.getByRole("button", { name: "Save Configuration" }));
    expect(onSave).toHaveBeenCalledExactlyOnceWith({ expected_revision: configFixture.revision, req_timeout: value });
});

it.each([" 1s ", "0s", "-1s", "9223372036854775808ns"])("blocks an invalid duration %j even without blur", value => {
    const onSave = vi.fn(); render(<ConfigForm config={configFixture} isPending={false} submitError={null} onSave={onSave} />, { initialEntries: ["/ui"] });
    fireEvent.change(screen.getByLabelText("Request Timeout"), { target: { value } });
    fireEvent.submit(screen.getByRole("button", { name: "Save Configuration" }).closest("form")!); expect(onSave).not.toHaveBeenCalled();
    expect(screen.getByLabelText("Request Timeout")).toHaveAttribute("aria-invalid", "true");
});
