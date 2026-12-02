import { describe, expect, it } from "vitest";
import { detectImport, validateImportOptions } from "../imports";

describe("import format detection", () => {
    it("detects HAR by contents", () => {
        expect(detectImport(JSON.stringify({ log: { version: "1.2", entries: [{}, {}] } })))
            .toEqual({ format: "har", version: "1.2", sourceCount: 2 });
    });
    it.each(["3.0.3", "3.1.0"])("detects OpenAPI JSON %s", version => {
        expect(detectImport(JSON.stringify({ openapi: version }))).toEqual({ format: "openapi", version });
    });
    it.each(["\uFEFF---\n# spec\nopenapi: '3.1.0'", "%YAML 1.2\n---\n\"openapi\": \"3.1.0\""])("detects YAML with directives, comments and quoted keys", text => {
        expect(detectImport(text)).toEqual({ format: "openapi", version: "3.1.0" });
    });
    it("detects Swagger YAML and JSON", () => {
        expect(detectImport("swagger: '2.0'\ninfo: {} ").format).toBe("openapi");
        expect(detectImport('{"swagger":"2.0"}').version).toBe("2.0");
    });
    it("accepts the FFUUZZ envelope, array and a single session", () => {
        const session = { id: "one", target: { host: "example.com" } };
        for (const value of [session, [session], { sessions: [session] }]) {
            expect(detectImport(JSON.stringify(value)).sessions).toEqual([session]);
        }
    });
    it("rejects empty, malformed and duplicate session input", () => {
        expect(() => detectImport(" ")).toThrow("empty");
        expect(() => detectImport("[]")).toThrow("no recording sessions");
        expect(() => detectImport("{bad")).toThrow("Failed to parse JSON");
        expect(() => detectImport('[{"id":"one","target":{}},{"id":"one","target":{}}]')).toThrow("duplicate");
        expect(() => detectImport('[{"id":3,"target":{}}]')).toThrow("Invalid recording");
    });
});

describe("import options", () => {
    it("bounds the number and encoded length of patterns", () => {
        expect(validateImportOptions("har", Array(65).fill("*/health").join("\n"), "")).toContain("64");
        expect(validateImportOptions("har", "я".repeat(1025), "")).toContain("2,048");
        expect(validateImportOptions("har", "*/health, /analytics/*", "")).toBeNull();
    });
    it("allows exactly 64 patterns and 2,048 UTF-8 bytes per pattern", () => {
        expect(validateImportOptions("har", Array(64).fill("*").join("\n"), "")).toBeNull();
        expect(validateImportOptions("har", "я".repeat(1024), "")).toBeNull();
        expect(validateImportOptions("har", "я".repeat(1024) + "a", "")).toContain("2,048");
    });
    it("bounds HAR options at exactly 16 KiB of UTF-8", () => {
        const patterns = [...Array<string>(7).fill("я".repeat(1023) + "a"), "я".repeat(1024)].join("\n");
        expect(new TextEncoder().encode(patterns)).toHaveLength(16_384);
        expect(validateImportOptions("har", patterns, "")).toBeNull();
        expect(validateImportOptions("har", "a" + patterns, "")).toContain("16 KiB");
    });
    it("bounds an OpenAPI base URL at exactly 16 KiB", () => {
        const prefix = "https://api.example/";
        const baseURL = prefix + "a".repeat(16_384 - prefix.length);
        expect(validateImportOptions("openapi", "", baseURL)).toBeNull();
        expect(validateImportOptions("openapi", "", baseURL + "a")).toContain("16 KiB");
    });
    it("accepts an optional HTTP base URL and rejects credentials and fragments", () => {
        expect(validateImportOptions("openapi", "", "")).toBeNull();
        expect(validateImportOptions("openapi", "", "https://example.com/v1")).toBeNull();
        for (const url of ["example.com", "file:///etc/passwd", "https://u:p@example.com", "https://example.com/#fragment", "https://example.com/?key=value"]) {
            expect(validateImportOptions("openapi", "", url)).not.toBeNull();
        }
    });
});
