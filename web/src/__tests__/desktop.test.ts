import { afterEach, describe, expect, it, vi } from "vitest";

const origin = "http://127.0.0.1:48123";
const token = "test_" + "a".repeat(40);

afterEach(() => { vi.unstubAllGlobals(); vi.resetModules(); });

async function bootstrap(value: unknown, actualOrigin = origin) {
    vi.resetModules();
    const page = { location: { origin: actualOrigin }, __FFUUZZ_DESKTOP__: value };
    vi.stubGlobal("window", page);
    const desktop = await import("@/desktop");
    desktop.initializeDesktop();
    const access = await import("@/api/access");
    return { desktop, access, page };
}

describe("desktop bootstrap", () => {
    it("installs an in-memory credential before requests and consumes the bootstrap", async () => {
        const { desktop, access, page } = await bootstrap({ token, origin, managedDatabase: true });
        expect(desktop.isDesktop()).toBe(true);
        expect(desktop.localAPIAvailableOffline()).toBe(true);
        expect(access.getAPIToken()).toBe(token);
        expect(page).not.toHaveProperty("__FFUUZZ_DESKTOP__");
        expect(localStorage.length).toBe(0);
        expect(sessionStorage.length).toBe(0);
    });

    it.each([
        undefined,
        { token, origin, managedDatabase: false },
        { token: "short", origin, managedDatabase: true },
        { token: token + "\n", origin, managedDatabase: true },
        { token, origin: "http://127.0.0.1:48124", managedDatabase: true },
        { token, origin: "http://localhost:48123", managedDatabase: true },
    ])("ignores absent, malformed or foreign bootstrap data (%#)", async value => {
        const { desktop, access, page } = await bootstrap(value);
        expect(desktop.isDesktop()).toBe(false);
        expect(access.getAPIToken()).toBe("");
        expect(page).not.toHaveProperty("__FFUUZZ_DESKTOP__");
    });

    it.each(["https://example.test", "http://192.168.1.2:48123", "http://localhost:48123"])("rejects matching non-desktop origin %s", async actualOrigin => {
        const { desktop, access } = await bootstrap({ token, origin: actualOrigin, managedDatabase: true }, actualOrigin);
        expect(desktop.isDesktop()).toBe(false);
        expect(access.getAPIToken()).toBe("");
    });
});
