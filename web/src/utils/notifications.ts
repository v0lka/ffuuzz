import { useSyncExternalStore } from "react";
import type { CampaignStats } from "@/types/api";

interface Notice {
    id: number;
    title: string;
    body: string;
}
interface NotificationState {
    enabled: boolean;
    delivery: "off" | "browser" | "in-app";
    message: string;
    notices: Notice[];
}
let state: NotificationState = { enabled: false, delivery: "off", message: "Notifications are off.", notices: [] };
let nextID = 0;
const listeners = new Set<() => void>();
const observed = new Map<string, { active: boolean; critical?: number; runId?: string }>();
const update = (value: Partial<NotificationState>) => {
    state = { ...state, ...value };
    listeners.forEach((listener) => listener());
};
const subscribe = (listener: () => void) => {
    listeners.add(listener);
    return () => {
        listeners.delete(listener);
    };
};
export const useNotificationState = () => useSyncExternalStore(subscribe, () => state);

// Permissions are requested exclusively by the user's Enable action.
export async function enableNotifications() {
    let granted = false;
    try {
        if (typeof Notification !== "undefined")
            granted =
                (Notification.permission === "default"
                    ? await Notification.requestPermission()
                    : Notification.permission) === "granted";
    } catch {
        /* The in-app channel remains available. */
    }
    update({
        enabled: true,
        delivery: granted ? "browser" : "in-app",
        message: granted
            ? "Browser notifications enabled for this page."
            : "Browser notifications unavailable or denied; in-app notifications enabled.",
    });
}
export function disableNotifications() {
    update({ enabled: false, delivery: "off", message: "Notifications are off.", notices: [] });
}
export function dismissNotifications() {
    update({ notices: [] });
}

function deliver(title: string, body: string) {
    if (!state.enabled) return;
    if (state.delivery === "browser") {
        try {
            if (Notification.permission !== "granted") throw new Error("Permission revoked");
            new Notification(title, { body });
            return;
        } catch {
            update({ delivery: "in-app", message: "Browser delivery unavailable; using in-app notifications." });
        }
    }
    update({ notices: [...state.notices.slice(-4), { id: ++nextID, title, body }] });
}

// Baseline the first observation; terminal transitions and increasing counts deduplicate reconnects.
export function observeCampaignStats(stats: CampaignStats) {
    const active = ["STARTING", "RUNNING", "STOPPING"].includes(stats.status);
    const terminal = ["FINISHED", "STOPPED", "FAILED"].includes(stats.status);
    const critical = stats.notifications?.critical_count;
    const cached = observed.get(stats.campaign_id);
    // A new run establishes its own baseline; reconnects retain the same run's deduplication.
    const previous = cached?.runId === stats.run_id ? cached : undefined;
    if (previous?.active && terminal)
        deliver(
            `FFUUZZ · Campaign ${stats.status.toLowerCase()}`,
            "An observed campaign has ended. Open FFUUZZ to review its results.",
        );
    if (previous?.critical !== undefined && critical !== undefined && critical > previous.critical)
        deliver(
            "FFUUZZ · Critical finding",
            "New confirmed Critical findings are available in an observed campaign. Open FFUUZZ to review them.",
        );
    if (!observed.has(stats.campaign_id) && observed.size >= 256) observed.delete(observed.keys().next().value!);
    observed.set(stats.campaign_id, {
        active: terminal ? false : active || previous?.active || false,
        critical: critical ?? previous?.critical,
        runId: stats.run_id,
    });
}

// Test isolation also models a fresh page, where notification opt-in never persists.
export function resetNotifications() {
    observed.clear();
    nextID = 0;
    update({ enabled: false, delivery: "off", message: "Notifications are off.", notices: [] });
}
