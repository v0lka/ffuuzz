import { describe, expect, it } from "vitest";
import { targetAuthority, targetOrigin } from "../target";
import { recordingOrigin } from "../campaignConfig";
import type { RecordingSession } from "@/types/api";

describe("target addresses", () => {
    it.each([
        ["example.test", "example.test:8443"],
        ["127.0.0.1", "127.0.0.1:8443"],
        ["::1", "[::1]:8443"],
        ["2001:db8::1", "[2001:db8::1]:8443"],
        ["[::1]", "[::1]:8443"],
    ])("formats %s without changing the stored host", (host, authority) => {
        const target = { scheme: "https", host, port: 8443, path: "/api" };
        expect(targetAuthority(target)).toBe(authority);
        expect(targetOrigin(target)).toBe(`https://${authority}`);
        expect(recordingOrigin({ target } as RecordingSession)).toBe(`https://${authority}`);
        expect(target.host).toBe(host);
    });
    it("keeps the empty seed suggestion", () => {
        expect(recordingOrigin()).toBe("");
    });
});
