import { setAPIToken } from "@/api/access";

interface DesktopBootstrap {
    token: string;
    origin: string;
    managedDatabase: true;
}

declare global {
    interface Window {
        __FFUUZZ_DESKTOP__?: unknown;
    }
}

let desktop = false;

// The native host supplies this before React mounts, only on its own origin.
export function initializeDesktop(): void {
    const value = window.__FFUUZZ_DESKTOP__;
    delete window.__FFUUZZ_DESKTOP__;
    if (!value || typeof value !== "object") return;
    const candidate = value as Partial<DesktopBootstrap>;
    if (
        candidate.managedDatabase !== true ||
        typeof candidate.token !== "string" ||
        candidate.token.length < 32 ||
        candidate.token.length > 512 ||
        /[^A-Za-z0-9_-]/.test(candidate.token) ||
        candidate.origin !== window.location.origin
    )
        return;
    const origin = new URL(candidate.origin);
    if (origin.protocol !== "http:" || origin.hostname !== "127.0.0.1" || !origin.port) return;
    desktop = true;
    setAPIToken(candidate.token);
}

export const isDesktop = () => desktop;
export const localAPIAvailableOffline = () => desktop;
