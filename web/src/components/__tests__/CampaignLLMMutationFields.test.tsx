import { useState } from "react";
import { describe, expect, it } from "vitest";
import { fireEvent, render, screen } from "@/test/test-utils";
import type { LLMMutationConfig } from "@/types/api";
import { CampaignLLMMutationFields } from "@/components/CampaignLLMMutationFields";

function Draft({ initial }: { initial?: LLMMutationConfig }) {
    const [config, setConfig] = useState(initial);
    return <><CampaignLLMMutationFields config={config} onChange={setConfig} /><output aria-label="LLM mutation draft">{JSON.stringify(config)}</output></>;
}
const draft = () => JSON.parse(screen.getByLabelText("LLM mutation draft").textContent!);

// Draft edits do not expand defaults or retain hidden preparation limits after disabling.
describe("LLM mutation preparation settings", () => {
    it("keeps a legacy absent config untouched until explicit opt-in", () => {
        render(<Draft />, { initialEntries: ["/ui"] });
        expect(screen.getByLabelText("LLM mutation draft")).toBeEmptyDOMElement();
        expect(screen.getByRole("checkbox", { name: "Enable LLM mutations" })).not.toBeChecked();
        expect(screen.getAllByRole("spinbutton")).toHaveLength(3);
        for (const input of screen.getAllByRole("spinbutton")) { expect(input).toBeDisabled(); expect(input).toHaveValue(0); }
        expect(screen.getByText(/Original values, field names and credentials/)).toHaveTextContent("before any target traffic");
        fireEvent.click(screen.getByRole("checkbox", { name: "Enable LLM mutations" })); expect(draft()).toEqual({ enabled: true });
        expect(screen.getAllByRole("spinbutton").every(input => !(input as HTMLInputElement).disabled)).toBe(true);
    });

    it("preserves zero defaults and explicit budgets, then clears every budget on disable", () => {
        render(<Draft initial={{ enabled: true, max_targets: 0, max_payloads: 32, timeout_sec: 300 }} />, { initialEntries: ["/ui"] });
        expect(draft()).toEqual({ enabled: true, max_targets: 0, max_payloads: 32, timeout_sec: 300 });
        expect(screen.queryByRole("alert")).not.toBeInTheDocument();
        fireEvent.click(screen.getByRole("checkbox", { name: "Enable LLM mutations" })); expect(draft()).toEqual({ enabled: false });
        fireEvent.click(screen.getByRole("checkbox", { name: "Enable LLM mutations" })); expect(draft()).toEqual({ enabled: true });
        expect(screen.getByLabelText("LLM mutation generated payloads")).toHaveValue(0);
    });

    it.each([
        ["json string fields", -1], ["json string fields", 33], ["json string fields", 1.5],
        ["generated payloads", 33], ["preparation timeout (seconds)", 301],
    ])("keeps an invalid %s draft visible for correction (%s)", (label, value) => {
        render(<Draft initial={{ enabled: true }} />, { initialEntries: ["/ui"] });
        fireEvent.change(screen.getByLabelText(`LLM mutation ${label}`), { target: { value: String(value) } });
        expect(screen.getByLabelText(`LLM mutation ${label}`)).toHaveAttribute("aria-invalid", "true");
        expect(screen.getByRole("alert")).toHaveTextContent("whole number");
    });

    it("explains and repairs disabled settings with stale nonzero budgets", () => {
        render(<Draft initial={{ enabled: false, max_targets: 8 }} />, { initialEntries: ["/ui"] });
        expect(screen.getByRole("alert")).toHaveTextContent("limits require enabled LLM mutations");
        fireEvent.click(screen.getByRole("checkbox", { name: "Enable LLM mutations" }));
        fireEvent.click(screen.getByRole("checkbox", { name: "Enable LLM mutations" }));
        expect(draft()).toEqual({ enabled: false }); expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    });
});
