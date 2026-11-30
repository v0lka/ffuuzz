import { beforeEach, afterEach, describe, it, expect, vi } from "vitest";
import { render, screen, fireEvent, act, waitFor } from "@testing-library/react";
import { NotificationControls } from "@/components/NotificationControls";
import { observeCampaignStats, resetNotifications } from "@/utils/notifications";
import type { CampaignStats } from "@/types/api";
const sent = vi.fn();
const request = vi.fn();
let throws = false;
class FakeNotification {
    static permission: NotificationPermission = "default";
    static requestPermission = request;
    constructor(title: string, options?: NotificationOptions) { sent(title, options); if (throws) throw new Error("Desktop delivery unavailable"); }
}
const stats = (status = "RUNNING", count = 0, latest = "old") => ({ campaign_id: "c1", status, notifications: { critical_count: count, latest_critical_id: latest }, name: "secret campaign", target_url: "https://secret.example/?token=private" }) as unknown as CampaignStats;
beforeEach(() => { act(() => resetNotifications()); sent.mockClear(); throws = false; FakeNotification.permission = "default"; request.mockReset().mockImplementation(async () => { FakeNotification.permission = "granted"; return "granted"; }); vi.stubGlobal("Notification", FakeNotification); });
afterEach(() => { act(() => resetNotifications()); vi.unstubAllGlobals(); });
async function enable() { fireEvent.click(screen.getByRole("button", { name: "Notification settings" })); fireEvent.click(screen.getByRole("button", { name: "Enable notifications" })); await screen.findByRole("button", { name: "Disable notifications" }); }
describe("Explicit notification opt-in", () => {
    it("never asks for permission or delivers before an explicit user action", () => {
        render(<NotificationControls />); act(() => { observeCampaignStats(stats()); observeCampaignStats(stats("FINISHED", 1, "new")); });
        expect(request).not.toHaveBeenCalled(); expect(sent).not.toHaveBeenCalled();
    });
    it("keeps important notices visible with settings collapsed and restores focus on Escape", async () => {
        FakeNotification.permission = "denied";
        render(<NotificationControls />); await enable();
        const toggle = screen.getByRole("button", { name: "Notification settings" });
        fireEvent.keyDown(screen.getByRole("button", { name: "Disable notifications" }), { key: "Escape" });
        expect(toggle).toHaveAttribute("aria-expanded", "false");
        expect(toggle).toHaveFocus();
        act(() => { observeCampaignStats(stats()); observeCampaignStats(stats("FAILED")); });
        expect(screen.getByRole("list", { name: "In-app notifications" })).toBeVisible();
        expect(screen.getByRole("list", { name: "In-app notifications" })).toHaveTextContent("Campaign failed");
        fireEvent.click(screen.getByRole("button", { name: "Dismiss notifications" }));
        expect(screen.queryByRole("list", { name: "In-app notifications" })).toBeNull();
        expect(request).not.toHaveBeenCalled();
    });
    it("deduplicates terminal and Critical events across repeated snapshots without HTTP secrets", async () => {
        render(<NotificationControls />); act(() => observeCampaignStats(stats("RUNNING", 1)));
        await enable(); expect(request).toHaveBeenCalledOnce();
        act(() => { observeCampaignStats(stats("FINISHED", 2, "new")); observeCampaignStats(stats("FINISHED", 2, "new")); });
        expect(sent).toHaveBeenCalledTimes(2); expect(sent.mock.calls[0]![0]).toContain("Campaign finished");
        expect(sent.mock.calls[1]![0]).toContain("Critical finding");
        expect(JSON.stringify(sent.mock.calls)).not.toMatch(/secret|private|token|example/);
    });
    it("baselines old terminal runs and newly available critical counters", async () => {
        render(<NotificationControls />); await enable();
        act(() => observeCampaignStats(stats("FINISHED", 10)));
        act(() => { observeCampaignStats({ campaign_id: "c2", status: "RUNNING" } as CampaignStats); observeCampaignStats({ ...stats("RUNNING", 20), campaign_id: "c2" }); });
        expect(sent).not.toHaveBeenCalled();
    });
    it("starts a new notification baseline for a new run and deduplicates its reconnects", async () => {
        render(<NotificationControls />); await enable();
        act(() => {
            observeCampaignStats({ ...stats("RUNNING", 1), run_id: "run-A" });
            observeCampaignStats({ ...stats("RUNNING", 10), run_id: "run-B" });
            observeCampaignStats({ ...stats("RUNNING", 10), run_id: "run-B" });
        });
        expect(sent).not.toHaveBeenCalled();
        act(() => {
            observeCampaignStats({ ...stats("FINISHED", 11), run_id: "run-B" });
            observeCampaignStats({ ...stats("FINISHED", 11), run_id: "run-B" });
        });
        expect(sent).toHaveBeenCalledTimes(2); expect(sent.mock.calls[0]![0]).toContain("Campaign finished"); expect(sent.mock.calls[1]![0]).toContain("Critical finding");
    });
    it("uses the current confirmed counter after a finding is removed or reclassified", async () => {
        render(<NotificationControls />); await enable();
        act(() => { observeCampaignStats(stats("RUNNING", 2, "old")); observeCampaignStats(stats("RUNNING", 1, "remaining")); });
        expect(sent).not.toHaveBeenCalled();
        act(() => { observeCampaignStats(stats("RUNNING", 2, "new")); observeCampaignStats(stats("RUNNING", 2, "new")); });
        expect(sent).toHaveBeenCalledOnce();
        expect(sent.mock.calls[0]![1].body).toContain("confirmed Critical findings");
    });
    it("notifies when an older finding is confirmed without changing the optional latest ID", async () => {
        render(<NotificationControls />); await enable();
        act(() => { observeCampaignStats(stats("RUNNING", 1, "newest")); observeCampaignStats(stats("RUNNING", 2, "newest")); observeCampaignStats(stats("RUNNING", 2, "newest")); });
        expect(sent).toHaveBeenCalledOnce();
        act(() => observeCampaignStats({ ...stats("RUNNING", 3), notifications: { critical_count: 3 } }));
        expect(sent).toHaveBeenCalledTimes(2);
    });
    it("uses in-app fallback when permission is denied and disables delivery on request", async () => {
        FakeNotification.permission = "denied"; render(<NotificationControls />); await enable();
        expect(request).not.toHaveBeenCalled();
        act(() => { observeCampaignStats(stats()); observeCampaignStats(stats("FAILED")); });
        expect(screen.getByRole("list", { name: "In-app notifications" })).toHaveTextContent("Campaign failed");
        fireEvent.click(screen.getByRole("button", { name: "Disable notifications" }));
        expect(screen.queryByRole("list", { name: "In-app notifications" })).not.toBeInTheDocument();
        expect(sent).not.toHaveBeenCalled();
    });
    it("survives missing browser APIs and constructor failure", async () => {
        vi.stubGlobal("Notification", undefined); const view = render(<NotificationControls />); await enable();
        act(() => { observeCampaignStats(stats()); observeCampaignStats(stats("STOPPED")); });
        expect(screen.getByText(/Campaign stopped/)).toBeInTheDocument(); view.unmount();
        resetNotifications(); vi.stubGlobal("Notification", FakeNotification); FakeNotification.permission = "granted"; throws = true;
        render(<NotificationControls />); await enable(); act(() => { observeCampaignStats(stats()); observeCampaignStats(stats("FINISHED")); });
        await waitFor(() => expect(screen.getByRole("list", { name: "In-app notifications" })).toHaveTextContent("Campaign finished"));
    });
});
