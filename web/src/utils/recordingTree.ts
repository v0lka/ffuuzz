import type { RecordingTreePageView, TreeOrigin, TreePathNode } from "@/types/api";

const compare = (a: string, b: string) => (a < b ? -1 : a > b ? 1 : 0);

// Counts are already subtree totals per page: add matching nodes without summing children again.
export function mergeRecordingTreePages(pages: readonly RecordingTreePageView[]): TreeOrigin[] {
    const origins = new Map<string, { origin: TreeOrigin; paths: Map<string, TreePathNode> }>();
    for (const page of pages)
        for (const incoming of page.items) {
            const key = JSON.stringify([incoming.scheme, incoming.host, incoming.port]);
            let merged = origins.get(key);
            if (!merged) {
                merged = { origin: { ...incoming, recording_count: 0, paths: [] }, paths: new Map() };
                origins.set(key, merged);
            }
            merged.origin.recording_count += incoming.recording_count;
            const stack = incoming.paths.map((node) => ({ node, destination: merged.origin.paths }));
            while (stack.length) {
                const { node: incomingNode, destination } = stack.pop()!;
                let node = merged.paths.get(incomingNode.full_path);
                if (!node) {
                    node = { ...incomingNode, recording_count: 0, children: [] };
                    merged.paths.set(node.full_path, node);
                    destination.push(node);
                }
                node.recording_count += incomingNode.recording_count;
                for (const child of incomingNode.children) stack.push({ node: child, destination: node.children });
            }
        }
    // Sort clones iteratively, retaining escaped and repeated separators verbatim.
    const result = [...origins.values()].map((value) => value.origin).sort((a, b) => compare(a.origin, b.origin));
    for (const origin of result) {
        const stack = [origin.paths];
        while (stack.length) {
            const nodes = stack.pop()!;
            nodes.sort((a, b) => compare(a.full_path, b.full_path));
            for (const node of nodes) if (node.children.length) stack.push(node.children);
        }
    }
    return result;
}
