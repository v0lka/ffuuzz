import { describe, expect, it } from "vitest";
import { array, arrayOrEmpty, type Check, decoder, fields, finite, lazy, listDecoder, nullable, object, optional, record, refine, text } from "../validation";

// Legacy null collections are converted only where a UI projection declares it.
describe("typed response checks", () => {
    it("normalizes nested optional nulls without changing the wire object or extra fields", () => {
        const read = decoder("projection", object({ rows: array(object({ label: optional(nullable(text)), headers: record(arrayOrEmpty(text)) })) }));
        const input = { rows: [{ label: null, headers: { Empty: null, Filled: ["value"] }, future: { enabled: true } }], future_root: 7 };
        expect(read(input)).toEqual({ rows: [{ label: undefined, headers: { Empty: [], Filled: ["value"] }, future: { enabled: true } }], future_root: 7 });
        expect(input.rows[0]!.label).toBeNull(); expect(input.rows[0]!.headers.Empty).toBeNull();
    });
    it("preserves required null measurements and meaningful zero values", () => {
        const read = decoder("measurement", object({ value: nullable(finite), optional: optional(nullable(finite)) }));
        expect(read({ value: null, optional: 0 })).toEqual({ value: null, optional: 0 });
        expect(read({ value: 0, optional: null })).toEqual({ value: 0, optional: undefined });
        expect(() => read({ optional: 0 })).toThrow("invalid measurement");
    });
    it("rejects undeclared nulls and malformed values after normalization", () => {
        const read = decoder("strict projection", object({ label: optional(text), values: arrayOrEmpty(finite) }));
        expect(() => read({ label: null, values: null })).toThrow();
        expect(() => read({ values: [null] })).toThrow();
        expect(() => read({ values: [Infinity] })).toThrow();
    });
    it("checks refinements after converting explicitly optional legacy values", () => {
        const read = decoder("bounds", refine(object({ min: finite, max: optional(nullable(finite)) }), value => value.max === undefined || value.max >= value.min));
        expect(read({ min: 0, max: null })).toEqual({ min: 0, max: undefined });
        expect(() => read({ min: 2, max: 1 })).toThrow();
    });
    it("propagates explicit collection normalization through recursive objects", () => {
        interface Node { label: string; children: Node[] }
        const node: Check<Node> = lazy(() => object({ label: text, children: arrayOrEmpty(node) }));
        expect(decoder("tree", node)({ label: "root", children: [{ label: "leaf", children: null }] })).toEqual({ label: "root", children: [{ label: "leaf", children: [] }] });
    });
    it("keeps empty list compatibility while validating every returned row", () => {
        const read = listDecoder("rows", object(fields("first second", text)));
        for (const empty of [null, undefined, []]) expect(read(empty)).toEqual([]);
        expect(() => read([{ first: "ok", second: 0 }])).toThrow();
        expect(() => read({ first: "ok", second: "ok" })).toThrow();
    });
});
