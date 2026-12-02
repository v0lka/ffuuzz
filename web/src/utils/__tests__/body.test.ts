import { describe, expect, it } from "vitest";
import { decodeBase64Bytes, decodeBodyText } from "@/utils/body";

const encode = (text: string) => btoa(String.fromCharCode(...new TextEncoder().encode(text)));

describe("captured body decoding", () => {
    it.each(["plain ASCII", "Привет, мир 🌍", '{"имя":"тест 🧪"}', "line\nwith\ttabs", ""])(
        "decodes UTF-8 text: %s", text => {
            expect(decodeBodyText(encode(text))).toEqual({ state: "text", text });
        },
    );

    it("preserves raw binary bytes for downloads", () => {
        expect([...decodeBase64Bytes(btoa("\x00\x01\x80\xff"))]).toEqual([0, 1, 128, 255]);
    });

    it("distinguishes binary controls, malformed UTF-8 and invalid base64", () => {
        expect(decodeBodyText(btoa("\x00\x01"))).toEqual({ state: "binary" });
        expect(decodeBodyText(btoa("\xff"))).toEqual({ state: "invalid_encoding" });
        expect(decodeBodyText("%%%")).toEqual({ state: "invalid_encoding" });
    });

    it("does not manufacture replacement characters at a split UTF-8 boundary", () => {
        const bytes = new TextEncoder().encode("Привет 🌍");
        const encoded = btoa(String.fromCharCode(...bytes.slice(0, -1)));
        expect(decodeBodyText(encoded)).toEqual({ state: "invalid_encoding" });
    });
    it("keeps a leading UTF-8 BOM as captured content", () => {
        expect(decodeBodyText(encode("\ufeffcontent"))).toEqual({ state: "text", text: "\ufeffcontent" });
    });
});
