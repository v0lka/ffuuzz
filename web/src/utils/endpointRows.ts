import type { TreeOrigin, TreePathNode } from "@/types/api";

export interface EndpointRow {
    key: string;
    origin: TreeOrigin;
    path: string;
    label: string;
    depth: number;
    count: number;
    hasChildren: boolean;
}

// Flatten only expanded branches, without recursion that can overflow on deep paths.
export function endpointRows(tree: TreeOrigin[], expanded: Set<string>): EndpointRow[] {
    const rows: EndpointRow[] = [];
    for (const origin of tree) {
        rows.push({
            key: origin.origin,
            origin,
            path: "",
            label: origin.origin,
            depth: 0,
            count: origin.recording_count,
            hasChildren: origin.paths.length > 0,
        });
        if (!expanded.has(origin.origin)) continue;
        const stack: { node: TreePathNode; depth: number }[] = origin.paths
            .slice()
            .reverse()
            .map((node) => ({ node, depth: 1 }));
        while (stack.length) {
            const { node, depth } = stack.pop()!;
            const key = origin.origin + node.full_path;
            rows.push({
                key,
                origin,
                path: node.full_path,
                label: node.segment || "/",
                depth,
                count: node.recording_count,
                hasChildren: node.children.length > 0,
            });
            if (expanded.has(key))
                for (let index = node.children.length - 1; index >= 0; index--)
                    stack.push({ node: node.children[index]!, depth: depth + 1 });
        }
    }
    return rows;
}
