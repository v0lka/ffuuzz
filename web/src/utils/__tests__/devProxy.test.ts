import { describe, expect, it } from "vitest";
import { devProxyHeaders } from "../devProxy";

describe("explicit local Vite proxy headers", () => {
    it.each(["localhost", "127.0.0.1", "[::1]"])("translates only the configured local UI origin: %s", host => {
        expect(devProxyHeaders({ origin: `http://${host}:5173`, referer: `http://${host}:5173/ui/config` })).toEqual({ Origin: "http://localhost:8081", Referer: "http://localhost:8081/ui/config" });
    });
    it("supports browser GET requests which send only a local Referer", () => {
        expect(devProxyHeaders({ referer: "http://127.0.0.1:5173/ui/recordings?page=2" })).toEqual({ Referer: "http://localhost:8081/ui/recordings?page=2" });
    });
    it.each(["https://attacker.example", "null", "http://localhost:5174", "http://localhost:5173.attacker.example", "http://localhost:5173@attacker.example", " http://localhost:5173", ["http://localhost:5173", "https://attacker.example"]])("preserves the backend rejection of foreign/malformed Origin (%#)", origin => {
        expect(devProxyHeaders({ origin, referer: "http://localhost:5173/ui/" })).toEqual({});
    });
    it.each(["https://attacker.example/ui/", "http://localhost:5173@attacker.example/ui/", "http://user@localhost:5173/ui/", " http://localhost:5173/ui/", "http://localhost:5173\\@attacker.example/ui/", "\x00http://localhost:5173/ui/", "not-a-url"])("does not authorize a foreign or malformed Referer (%#)", referer => {
        expect(devProxyHeaders({ referer })).toEqual({});
    });
    it("does not introduce credentials or change requests without browser headers", () => { expect(devProxyHeaders({ host: "localhost:5173" })).toEqual({}); });
});
