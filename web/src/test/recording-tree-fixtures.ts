import type { RecordingTreePageView, TreeOrigin, TreePathNode } from "@/types/api";

export const treeOriginFixture: Omit<TreeOrigin, "paths" | "recording_count"> = { origin: "https://example.test:443", scheme: "https", host: "example.test", port: 443 };
const path = (segment: string, full_path: string, recording_count: number, children: TreePathNode[] = []): TreePathNode => ({ segment, full_path, recording_count, children });

// Common parents span pages; root represents only its own recorded endpoint.
export const recordingTreePages: RecordingTreePageView[] = [
    { counts_scope: "page", next_offset: 50, items: [{ ...treeOriginFixture, recording_count: 4, paths: [path("", "/", 1), path("api", "/api", 3, [path("users", "/api/users", 2, [path("a", "/api/users/a", 2)])])] }] },
    { counts_scope: "page", next_offset: 100, items: [{ ...treeOriginFixture, recording_count: 5, paths: [path("api", "/api", 5, [path("users", "/api/users", 2, [path("b", "/api/users/b", 2)]), path("orders", "/api/orders", 3)])] }] },
    { counts_scope: "page", items: [{ origin: "http://other.test:80", scheme: "http", host: "other.test", port: 80, recording_count: 1, paths: [path("", "/", 1)] }] },
];
