import { describe, expect, it } from "vitest";
import { mergeRecordingTreePages } from "../recordingTree";
import { recordingTreePages, treeOriginFixture } from "@/test/recording-tree-fixtures";
import type { RecordingTreePageView, TreePathNode } from "@/types/api";

describe("paged endpoint trees", () => {
    it("merges shared parents and children, adding page counts once while keeping root separate", () => {
        const original = JSON.stringify(recordingTreePages);
        const tree = mergeRecordingTreePages(recordingTreePages);
        const origin = tree.find(row => row.origin === treeOriginFixture.origin)!;
        expect(origin.recording_count).toBe(9);
        expect(origin.paths).toEqual([
            { segment: "", full_path: "/", recording_count: 1, children: [] },
            { segment: "api", full_path: "/api", recording_count: 8, children: [
                { segment: "orders", full_path: "/api/orders", recording_count: 3, children: [] },
                { segment: "users", full_path: "/api/users", recording_count: 4, children: [
                    { segment: "a", full_path: "/api/users/a", recording_count: 2, children: [] },
                    { segment: "b", full_path: "/api/users/b", recording_count: 2, children: [] },
                ] },
            ] },
        ]);
        expect(tree.map(row => row.origin)).toEqual(["http://other.test:80", treeOriginFixture.origin]);
        expect(JSON.stringify(recordingTreePages)).toBe(original);
        expect(mergeRecordingTreePages(recordingTreePages)).toEqual(tree);
    });
    it("keeps escaped, repeated and trailing separators as distinct endpoint identities", () => {
        const paths = ["/a%2Fb", "/a/", "/a//", "/a"].map(full_path => ({ segment: full_path, full_path, recording_count: 1, children: [] }));
        const tree = mergeRecordingTreePages([{ counts_scope: "page", items: [{ ...treeOriginFixture, recording_count: 4, paths }] }]);
        expect(tree[0]!.paths.map(row => row.full_path)).toEqual(["/a", "/a%2Fb", "/a/", "/a//"]);
        expect(paths[0]!.full_path).toBe("/a%2Fb");
    });
    it("does not combine different schemes or ports even for the same host", () => {
        const origins = [treeOriginFixture, { ...treeOriginFixture, origin: "http://example.test:443", scheme: "http" }, { ...treeOriginFixture, origin: "https://example.test:8443", port: 8443 }];
        const tree = mergeRecordingTreePages([{ counts_scope: "page", items: origins.map(origin => ({ ...origin, recording_count: 1, paths: [] })) }]);
        expect(tree).toHaveLength(3); expect(tree.every(origin => origin.recording_count === 1)).toBe(true);
    });
    it("clones and merges deep branches iteratively without changing source nodes", () => {
        let node: TreePathNode = { segment: "leaf", full_path: "/leaf", recording_count: 1, children: [] };
        for (let index = 0; index < 6000; index++) node = { segment: String(index), full_path: `/${index}`, recording_count: 1, children: [node] };
        const page: RecordingTreePageView = { counts_scope: "page", items: [{ ...treeOriginFixture, recording_count: 1, paths: [node] }] };
        const tree = mergeRecordingTreePages([page, page]);
        expect(tree[0]!.recording_count).toBe(2);
        let merged = tree[0]!.paths[0]!;
        let depth = 0;
        while (merged.children.length) { expect(merged.recording_count).toBe(2); merged = merged.children[0]!; depth++; }
        expect(depth).toBe(6000); expect(merged.recording_count).toBe(2); expect(node.recording_count).toBe(1);
    });
    it("handles empty collections without inventing a root", () => {
        expect(mergeRecordingTreePages([])).toEqual([]);
        expect(mergeRecordingTreePages([{ counts_scope: "page", items: [] }])).toEqual([]);
    });
});
