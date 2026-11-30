import { describe, it, expect, vi, afterEach } from "vitest";
import { act, fireEvent, render, screen, waitFor, within } from "@/test/test-utils";
import { focusManager } from "@tanstack/react-query";
import { Route, Routes } from "react-router-dom";
import userEvent from "@testing-library/user-event";
import { APIAccess } from "@/components/APIAccess";
import Layout from "@/components/Layout";
import DashboardPage from "@/pages/DashboardPage";
import { getAPIToken, isAPIAuthRequired, requireAPIToken, setAPIToken } from "@/api/access";
import { apiFetch } from "@/api/client";
import { findingFixture } from "@/test/finding-fixtures";
import { useModalDialog } from "@/hooks/useModalDialog";

function DraftDialog() {
    const dialog = useModalDialog();
    return <dialog ref={dialog} aria-label="Draft"><input aria-label="Draft text" defaultValue="Keep this draft" /></dialog>;
}

afterEach(() => { focusManager.setFocused(undefined); setAPIToken(""); vi.unstubAllGlobals(); });
describe("API access controls", () => {
    it("checks credentials before applying them and keeps tokens out of storage", async () => {
        requireAPIToken();
        const fetcher = vi.fn().mockResolvedValueOnce({ ok: false, status: 401 }).mockResolvedValueOnce({ ok: true, status: 200 });
        vi.stubGlobal("fetch", fetcher);
        render(<APIAccess />, { initialEntries: ["/ui"] });
        const input = screen.getByLabelText("API token");
        await userEvent.type(input, "bad-token");
        await userEvent.click(screen.getByRole("button", { name: "Check and apply" }));
        expect(await screen.findByRole("alert")).toHaveTextContent("not accepted");
        expect(getAPIToken()).toBe("");
        await userEvent.clear(input);
        await userEvent.type(input, "accepted-token");
        await userEvent.click(screen.getByRole("button", { name: "Check and apply" }));
        await waitFor(() => expect(getAPIToken()).toBe("accepted-token"));
        expect(screen.queryByLabelText("API token")).not.toBeInTheDocument();
        expect(localStorage.length).toBe(0);
    });

    it("hides cached findings on 401 and waits for fresh data after reauthentication", async () => {
        const original = "o".repeat(32), replacement = "n".repeat(32);
        const path = "/synthetic-finding-before-restart";
        let deliverFindings!: (response: Response) => void;
        const freshFindings = new Promise<Response>(resolve => { deliverFindings = resolve; });
        let serverToken = original;
        setAPIToken(original);
        const fetcher = vi.fn(async (url: string, init?: RequestInit) => {
            if (new Headers(init?.headers).get("Authorization") !== `Bearer ${serverToken}`) {
                return Response.json({ error: "AUTHENTICATION_REQUIRED", message: "API token is required", request_id: "test" }, { status: 401 });
            }
            if (url === "/healthz") return Response.json({ status: "ok", db: "ok", time: "2026-10-16T10:00:00Z" });
            if (url.includes("/dashboard/summary")) return Response.json({ recordings: 1, campaigns: 0, active_campaigns: 0, findings: 1 });
            if (url.includes("/findings?")) return serverToken === original ? Response.json([{ ...findingFixture, endpoint: path }]) : freshFindings;
            return Response.json([]);
        });
        vi.stubGlobal("fetch", fetcher);
        render(<Routes><Route element={<Layout />}><Route index element={<>
            <DashboardPage />
            <DraftDialog />
        </>} /></Route></Routes>, { initialEntries: ["/ui"] });
        const findings = within(await screen.findByRole("region", { name: "Recent HTTP findings" }));
        const cached = await findings.findByText(path);
        expect(cached).toBeVisible();
        const dialog = screen.getByLabelText("Draft text", { selector: "input" }).closest("dialog")!;
        expect(dialog.open).toBe(true);

        // Simulate a restart on the same address with a replacement token.
        serverToken = replacement;
        await act(async () => { focusManager.setFocused(false); focusManager.setFocused(true); });
        await screen.findByRole("button", { name: "API token required" });
        expect(cached).not.toBeVisible();
        expect(dialog.open).toBe(false);

        fireEvent.change(screen.getByLabelText("API token"), { target: { value: replacement } });
        fireEvent.click(screen.getByRole("button", { name: "Check and apply" }));
        await waitFor(() => expect(fetcher.mock.calls.some(([url, init]) =>
            url.includes("/findings?") && new Headers(init?.headers).get("Authorization") === `Bearer ${replacement}`,
        )).toBe(true));
        expect(findings.queryByText(path)).toBeNull();
        expect(dialog.open).toBe(true);
        expect(screen.getByLabelText("Draft text")).toHaveValue("Keep this draft");

        await act(async () => deliverFindings(Response.json([{ ...findingFixture, endpoint: "/fresh-finding" }])));
        expect(await findings.findByText("/fresh-finding")).toBeVisible();
    });

    it("ignores a late 401 from before the same token was reverified", async () => {
        let deliverOldResponse!: (response: Response) => void;
        vi.stubGlobal("fetch", vi.fn(() => new Promise<Response>(resolve => { deliverOldResponse = resolve; })));
        setAPIToken("test-token");
        const request = apiFetch("/api/v1/findings");
        requireAPIToken();
        setAPIToken("test-token");
        deliverOldResponse(new Response(null, { status: 401 }));
        await request;
        expect(isAPIAuthRequired()).toBe(false);
    });
});
