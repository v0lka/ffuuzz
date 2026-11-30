import { describe, it, expect } from "vitest";
import { render, screen, fireEvent } from "@/test/test-utils";
import { FindingsTable } from "@/components/FindingsTable";
import type { Finding } from "@/types/api";

const ROUTE = { initialEntries: ["/ui"] };

// Helpers

function createTestFinding(overrides: Partial<Finding> = {}): Finding {
    return {
        id: "f-001",
        campaign_id: "camp-abc12345",
        type: "TIMEOUT",
        status: "UNCONFIRMED",
        signature: "sig-1",
        method: "GET",
        endpoint: "/api/v1/users",
        details: {},
        minimized: false,
        mutation_type: "json:string_mutation",
        mutation_payload: '{"key":"value"}',
        created_at: "2025-01-01T00:00:00Z",
        ...overrides,
    };
}

// FindingsTable

describe("FindingsTable", () => {
    it("labels legacy empty severity as unassigned in both presentations", () => {
        render(<FindingsTable findings={[createTestFinding({ severity: "" })]} />, ROUTE);
        expect(screen.getByText("Severity: Not assigned")).toBeInTheDocument();
        fireEvent.click(screen.getByRole("button", { name: "Full table" }));
        expect(screen.getByText("Severity: Not assigned")).toBeInTheDocument();
    });

    it("retains every column in the optional full table", () => {
        render(<FindingsTable findings={[createTestFinding()]} />, ROUTE);
        fireEvent.click(screen.getByRole("button", { name: "Full table" }));

        expect(screen.getByText("Type")).toBeInTheDocument();
        expect(screen.getByText("Status")).toBeInTheDocument();
        expect(screen.getByText("Method")).toBeInTheDocument();
        expect(screen.getByText("Endpoint")).toBeInTheDocument();
        expect(screen.getByText("Mutation")).toBeInTheDocument();
        expect(screen.getByText("Payload")).toBeInTheDocument();
        expect(screen.getByText("When")).toBeInTheDocument();
    });


    it("renders Campaign column when showCampaign=true", () => {
        render(
            <FindingsTable
                findings={[createTestFinding()]}
                showCampaign={true}
                campaignNames={new Map([["camp-abc12345", "My Campaign"]])}
            />,
            ROUTE,
        );

        expect(screen.getByText("Campaign")).toBeInTheDocument();
    });


    it("does NOT render Campaign column when showCampaign=false", () => {
        render(
            <FindingsTable
                findings={[createTestFinding()]}
                showCampaign={false}
            />,
            ROUTE,
        );

        expect(screen.queryByText("Campaign")).not.toBeInTheDocument();
    });


    it("renders finding type badges with correct colors", () => {
        render(
            <FindingsTable
                findings={[createTestFinding({ type: "TIMEOUT" })]}
            />,
            ROUTE,
        );

        const badge = screen.getByText("TIMEOUT");
        expect(badge.className).toContain("badge-warning");
        expect(badge.className).toContain("badge");
    });


    it("renders mutation type truncated (after last colon)", () => {
        render(
            <FindingsTable
                findings={[createTestFinding({ mutation_type: "json:string_mutation" })]}
            />,
            ROUTE,
        );

        // formatMutationType strips everything before (and including) the last colon,
        // producing "string_mutation". Since it is 15 chars (fits in 18), no middle-truncation.
        expect(screen.getByText("string_mutation")).toBeInTheDocument();
    });


    it("renders endpoint as a primary link with a full tooltip", () => {
        render(
            <FindingsTable
                findings={[createTestFinding({ endpoint: "/api/v1/users/long/path" })]}
            />,
            ROUTE,
        );

        const endpoint = screen.getByText("/api/v1/users/long/path");
        expect(endpoint).toHaveAttribute("title", "/api/v1/users/long/path");
        expect(screen.getByRole("link", { name: "GET /api/v1/users/long/path" })).toHaveAttribute("href", "/ui/findings/f-001");
        expect(screen.getAllByRole("columnheader")).toHaveLength(3);
    });


    it("retains the full payload and tooltip in expandable details", () => {
        render(
            <FindingsTable
                findings={[createTestFinding({ mutation_payload: '{"foo":"bar"}' })]}
            />,
            ROUTE,
        );

        const el = screen.getByText('{"foo":"bar"}');
        expect(el).toBeInTheDocument();
        expect(el).toHaveAttribute("title", '{"foo":"bar"}');
        expect(el.closest("details")).not.toHaveAttribute("open");
        fireEvent.click(screen.getByText("Details", { selector: "summary" }));
        expect(el).toBeVisible();
    });

    it("renders dash for missing mutation_payload", () => {
        render(
            <FindingsTable
                findings={[createTestFinding({ mutation_payload: undefined })]}
            />,
            ROUTE,
        );

        const el = screen.getByText("-");
        expect(el).toBeInTheDocument();
        expect(el).toHaveAttribute("title", "-");
    });


    it("renders LLM classification in UPPERCASE with badge-success for vulnerabilities", () => {
        render(
            <FindingsTable
                findings={[
                    createTestFinding({
                        llm_analysis: {
                            classification: "SQL Injection",
                            severity: "HIGH",
                            confidence: 0.9,
                            exploitability: "Easy",
                            remediation: "Use parameterized queries",
                            description: "SQL injection found",
                            analyzed_at: "2025-01-01T00:00:00Z",
                            model_used: "gpt-4",
                        },
                    }),
                ]}
            />,
            ROUTE,
        );

        expect(screen.getByText("SQL INJECTION")).toBeInTheDocument();
        expect(screen.getByText("LLM")).toBeInTheDocument();
        const badge = screen.getByTitle("LLM triage: SQL INJECTION");
        expect(badge).toBeInTheDocument();
        expect(badge.className).toContain("badge-success");
    });

    it("renders NO VULNERABILITY classification with badge-ghost", () => {
        render(
            <FindingsTable
                findings={[
                    createTestFinding({
                        llm_analysis: {
                            classification: "No Vulnerability",
                            severity: "INFO",
                            confidence: 0.2,
                            exploitability: "N/A",
                            remediation: "N/A",
                            description: "No security impact",
                            analyzed_at: "2025-01-01T00:00:00Z",
                            model_used: "gpt-4",
                        },
                    }),
                ]}
            />,
            ROUTE,
        );

        expect(screen.getByText("NO VULNERABILITY")).toBeInTheDocument();
        expect(screen.getByText("UNCONFIRMED")).toBeInTheDocument();
        expect(screen.getByText("LLM assessment")).toBeInTheDocument();
        const badge = screen.getByTitle("LLM triage: NO VULNERABILITY");
        expect(badge).toBeInTheDocument();
        expect(badge.className).toContain("badge-ghost");
    });


    it("renders FindingStatusBadge when no llm_analysis", () => {
        render(
            <FindingsTable
                findings={[createTestFinding({ status: "CONFIRMED" })]}
            />,
            ROUTE,
        );

        expect(screen.getByText("CONFIRMED")).toBeInTheDocument();
        expect(screen.queryByText("LLM")).not.toBeInTheDocument();
    });


    it("links campaign name when showCampaign=true with campaignNames Map", () => {
        render(
            <FindingsTable
                findings={[createTestFinding({ campaign_id: "camp-abc12345" })]}
                showCampaign={true}
                campaignNames={new Map([["camp-abc12345", "My Campaign"]])}
            />,
            ROUTE,
        );

        // The link text is the name from the Map, not the ID.
        const link = screen.getByText("My Campaign");
        expect(link).toBeInTheDocument();
        expect(link).toHaveAttribute("href", "/ui/campaigns/camp-abc12345");
    });


    it("falls back to campaign_id truncated when no campaignNames provided", () => {
        render(
            <FindingsTable
                findings={[createTestFinding({ campaign_id: "camp-longid12345" })]}
                showCampaign={true}
            />,
            ROUTE,
        );

        // Without a campaignNames map, the component shows the first 8 chars of the id.
        const link = screen.getByText("camp-lon");
        expect(link).toBeInTheDocument();
        expect(link).toHaveAttribute("href", "/ui/campaigns/camp-longid12345");
    });
});
