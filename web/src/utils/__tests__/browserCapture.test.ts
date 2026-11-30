import { describe, expect, it } from "vitest";
import { browserCaptureDraft, captureOrigin, captureReason } from "../browserCapture";

describe("test browser explicit scope", () => {
    it("requires the target origin, preserves target queries only in the draft and deduplicates exact origins", () => {
        expect(browserCaptureDraft("https://shop.test/products?q=private", "https://shop.test\nhttps://api.shop.test:8443\nhttps://shop.test/")).toEqual({ target_url: "https://shop.test/products?q=private", allowed_origins: ["https://shop.test", "https://api.shop.test:8443"] });
        expect(() => browserCaptureDraft("https://shop.test/", "https://shop.test:8443")).toThrow("Include the target origin");
    });
    it.each(["file:///tmp/test", "https://user:password@shop.test", "javascript:alert(1)"])("rejects unsupported target %s", target => {
        expect(() => browserCaptureDraft(target, "https://shop.test")).toThrow("valid HTTP(S)");
    });
    it.each(["https://shop.test/path", "https://shop.test/?secret=1", "https://shop.test/#secret", "https://shop.test/#", "https://shop.test/?", "https://user@shop.test"])("rejects non-origin allowlist entry %s", origin => {
        expect(() => browserCaptureDraft("https://shop.test", origin)).toThrow("Allowed origins");
    });
    it("preserves a SPA deep-link fragment only in the target, while safely rendering its origin", () => {
        expect(browserCaptureDraft("https://shop.test/#/dashboard?view=private", "https://shop.test")).toEqual({ target_url: "https://shop.test/#/dashboard?view=private", allowed_origins: ["https://shop.test"] });
        expect(captureOrigin("https://shop.test/#/dashboard?view=private")).toBe("https://shop.test");
    });
    it("never exposes a blocked path/query through an origin or reason label", () => {
        expect(captureOrigin("https://shop.test/private?token=SECRET")).toBe("https://shop.test");
        expect(captureReason("SCOPE_DENIED")).toBe("SCOPE_DENIED");
        expect(captureReason("https://shop.test/private?token=SECRET")).toBe("Reason not available");
    });
});
