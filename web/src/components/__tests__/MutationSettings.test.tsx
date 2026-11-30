import { describe, it, expect, vi, beforeEach } from "vitest";
import { useState } from "react";
import { render, screen, waitFor } from "@/test/test-utils";
import userEvent from "@testing-library/user-event";
import { MutationSettings } from "@/components/MutationSettings";
import { defaultCampaignConfig } from "@/components/CampaignConfigForm";
import type { MutationCatalog, MutationConfig } from "@/types/api";
import { llmMutationCatalog } from "@/test/llm-mutation-fixtures";

const catalog: MutationCatalog = { categories: [
    { id: "param", label: "Parameters", enabled_field: "params", operators_field: "param_operators", default_operators: ["add", "remove"], operators: [{ name: "add" }, { name: "remove" }] },
    { id: "primitive", label: "Primitive Body", enabled_field: "primitive_body", operators_field: "primitive_operators", default_operators: ["bitflip"], operators: [{ name: "bitflip" }] },
    { id: "json", label: "JSON Body", enabled_field: "json_body", operators_field: "json_operators", default_operators: ["type_substitute"], operators: [{ name: "type_substitute" }, { name: "invalid_number", requires: ["allow_malformed_json"] }] },
] };
let latest: MutationConfig;
function Harness() {
    const [config, setConfig] = useState(defaultCampaignConfig.mutations);
    latest = config;
    return <MutationSettings config={config} onChange={setConfig} onError={vi.fn()} />;
}
async function openCategory(label: string) {
    const toggle = await screen.findByRole("checkbox", { name: label });
    await userEvent.click(toggle.closest("summary")!);
}
beforeEach(() => {
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue({ ok: true, status: 200, json: async () => catalog }));
});

describe("MutationSettings", () => {
    // Nested LLM opt-in cannot be treated as a flat boolean or operator array.
    it("renders the LLM category as bounded preparation without inventing llm_operators", async () => {
        vi.mocked(fetch).mockResolvedValue({ ok: true, status: 200, json: async () => llmMutationCatalog } as Response);
        render(<Harness />, { initialEntries: ["/ui"] });
        const toggle = await screen.findByRole("checkbox", { name: "Enable LLM mutations" });
        expect(latest.llm).toBeUndefined(); await userEvent.click(toggle);
        expect(latest.llm).toEqual({ enabled: true }); expect(Object.prototype.hasOwnProperty.call(latest, "llm.enabled")).toBe(false); expect(latest).not.toHaveProperty("llm_operators");
        expect(screen.queryByRole("checkbox", { name: /json_string/ })).not.toBeInTheDocument();
    });
    it("removes an operator, re-adds it, and disables a category when the last operator is removed", async () => {
        render(<Harness />, { initialEntries: ["/ui"] });
        await openCategory("Parameters");
        const add = screen.getByRole("checkbox", { name: "Parameters: add" });
        const remove = screen.getByRole("checkbox", { name: "Parameters: remove" });
        await userEvent.click(add);
        expect(latest.param_operators).toEqual(["remove"]);
        await userEvent.click(add);
        expect(latest.param_operators).toEqual(["remove", "add"]);
        await userEvent.click(remove);
        await userEvent.click(add);
        expect(latest.params).toBe(false);
        expect(latest.param_operators).toBeUndefined();
        expect(screen.getByRole("checkbox", { name: "Parameters" })).not.toBeChecked();
    });
    it("requires explicit primitive selection and malformed mode", async () => {
        render(<Harness />, { initialEntries: ["/ui"] });
        await openCategory("Primitive Body");
        expect(screen.getByRole("checkbox", { name: "Primitive Body: bitflip" })).toBeDisabled();
        await userEvent.click(screen.getByRole("checkbox", { name: "Primitive Body" }));
        expect(latest.primitive_body).toBe(true);
        await openCategory("JSON Body");
        const invalid = screen.getByRole("checkbox", { name: "JSON Body: invalid_number" });
        expect(invalid).toBeDisabled();
        await userEvent.click(screen.getByText("Payload modes and sequence dependencies"));
        await userEvent.click(screen.getByRole("checkbox", { name: "Allow malformed JSON numbers" }));
        expect(invalid).toBeEnabled();
        expect(invalid).toBeChecked();
        await userEvent.click(invalid);
        await userEvent.click(invalid);
        expect(latest.json_operators).toContain("invalid_number");
        await userEvent.click(screen.getByRole("checkbox", { name: "Allow malformed JSON numbers" }));
        expect(latest.json_operators).not.toContain("invalid_number");
    });
    it("loads a global and endpoint dictionary file and rejects malformed edits", async () => {
        render(<Harness />, { initialEntries: ["/ui"] });
        await screen.findByRole("checkbox", { name: "Parameters" });
        await userEvent.click(screen.getByText("Header dictionaries"));
        const dictionary = { global: { "X-Test": ["one", "two"] }, endpoints: { "/api": { Cookie: ["x=y"] } } };
        await userEvent.upload(screen.getByLabelText("Load header dictionary JSON"), new File([JSON.stringify(dictionary)], "dict.json", { type: "application/json" }));
        await waitFor(() => expect(latest.header_dictionary).toEqual(dictionary.global));
        expect(latest.header_endpoint_dictionary).toEqual(dictionary.endpoints);
        const editor = screen.getByRole("textbox", { name: "Header dictionary JSON" });
        await userEvent.clear(editor);
        await userEvent.type(editor, 'invalid');
        expect(screen.getByRole("alert")).toHaveTextContent(/JSON|Unexpected/);
        expect(latest.header_dictionary).toBeUndefined();
    });
});
