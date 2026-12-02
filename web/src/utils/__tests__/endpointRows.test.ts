import { describe, expect, it } from "vitest";
import { endpointRows } from "../endpointRows";
import type { TreeOrigin, TreePathNode } from "@/types/api";

describe("endpoint visibility", () => {
    it("keeps origin and path identity and omits collapsed descendants", () => {
        const origin: TreeOrigin = { origin: "https://[::1]:443", scheme: "https", host: "::1", port: 443, recording_count: 2, paths: [{ segment: "api", full_path: "/api", recording_count: 2, children: [{ segment: "users", full_path: "/api/users", recording_count: 1, children: [] }] }] };
        expect(endpointRows([origin], new Set()).map(row => row.path)).toEqual([""]);
        expect(endpointRows([origin], new Set([origin.origin])).map(row => row.path)).toEqual(["", "/api"]);
        const rows = endpointRows([origin], new Set([origin.origin, origin.origin + "/api"]));
        expect(rows.map(row => row.path)).toEqual(["", "/api", "/api/users"]);
        expect(rows[2]).toMatchObject({ key: origin.origin + "/api/users", origin, depth: 2 });
    });
    it("handles a deeply expanded path without recursive traversal", () => {
        let node: TreePathNode = { segment: "end", full_path: "/end", recording_count: 1, children: [] };
        const expanded = new Set<string>(["example.test"]);
        for (let index = 0; index < 6000; index++) { node = { segment: `${index}`, full_path: `/${index}`, recording_count: 1, children: [node] }; expanded.add("example.test" + node.full_path); }
        const rows = endpointRows([{ origin: "example.test", scheme: "https", host: "example.test", port: 443, recording_count: 1, paths: [node] }], expanded);
        expect(rows).toHaveLength(6002);
        expect(rows[rows.length - 1]?.path).toBe("/end");
    });
});
