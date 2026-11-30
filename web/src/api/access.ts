import { useSyncExternalStore } from "react";

let token = "";
let required = false;
let revision = 0;
const listeners = new Set<() => void>();
const notify = () => listeners.forEach((listener) => listener());
const subscribe = (listener: () => void) => {
    listeners.add(listener);
    return () => {
        listeners.delete(listener);
    };
};

export const getAPIToken = () => token;
export const getAPIAccessRevision = () => revision;
export const isAPIAuthRequired = () => required;

// An already accepted response can arrive after the browser loses API access.
export function assertCurrentAPIAccess(startedAt: number) {
    if (required || revision !== startedAt) {
        throw new Error("API access changed. Verify access and try again.");
    }
}

export function setAPIToken(value: string) {
    const next = value.trim();
    if (token === next && !required) return;
    token = next;
    required = false;
    revision++;
    notify();
}
export function requireAPIToken() {
    if (required) return;
    required = true;
    revision++;
    notify();
}
export const useAPIToken = () => useSyncExternalStore(subscribe, getAPIToken);
export const useAPIAccessRevision = () => useSyncExternalStore(subscribe, getAPIAccessRevision);
export const useAPIAuthRequired = () => useSyncExternalStore(subscribe, isAPIAuthRequired);
