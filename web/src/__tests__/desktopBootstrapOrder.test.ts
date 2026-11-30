// @vitest-environment-options {"url":"http://127.0.0.1:48123/ui/"}
import { expect, it } from "vitest";
import { onlineManager } from "@tanstack/react-query";
import { createAppQueryClient } from "@/App";
import { initializeDesktop, isDesktop } from "@/desktop";
import { getAPIToken, setAPIToken } from "@/api/access";

it("applies desktop options even when App was imported before the native bootstrap", async () => {
    expect(isDesktop()).toBe(false);
    const ordinary = createAppQueryClient();
    expect(ordinary.getDefaultOptions().queries?.networkMode).toBe("online");
    ordinary.clear();
    window.__FFUUZZ_DESKTOP__ = { token: "a".repeat(64), origin: window.location.origin, managedDatabase: true };
    initializeDesktop();
    expect(isDesktop()).toBe(true);
    expect(getAPIToken()).toBe("a".repeat(64));
    const client = createAppQueryClient();
    const previous = onlineManager.isOnline();
    onlineManager.setOnline(false);
    try {
        expect(await client.fetchQuery({ queryKey: ["bootstrap-order"], queryFn: async () => "local result" })).toBe("local result");
        expect(client.getDefaultOptions().mutations?.networkMode).toBe("always");
    } finally { client.clear(); onlineManager.setOnline(previous); setAPIToken(""); }
});
