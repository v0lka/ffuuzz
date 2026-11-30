import type { EndpointCoverage } from "@/types/visualization";

export const endpointKey = (endpoint: Pick<EndpointCoverage, "method" | "path">) =>
    `${endpoint.method} ${endpoint.path}`;
export const coverageState = (endpoint: EndpointCoverage) =>
    endpoint.requests_sent === 0 ? "Not sent" : endpoint.findings > 0 ? "Findings" : "Tested";
export interface CoverageNode {
    label: string;
    children: Map<string, CoverageNode>;
    endpoints: EndpointCoverage[];
}

// Compact very deep paths while preserving the complete endpoint identity at leaves.
export function coverageTree(endpoints: EndpointCoverage[]): CoverageNode {
    const root: CoverageNode = { label: "/", children: new Map(), endpoints: [] };
    for (const endpoint of endpoints) {
        const segments = endpoint.path.split("/").filter(Boolean);
        const path = segments.length > 12 ? [...segments.slice(0, 11), segments.slice(11).join("/")] : segments;
        let node = root;
        for (const segment of path) {
            if (!node.children.has(segment))
                node.children.set(segment, { label: segment, children: new Map(), endpoints: [] });
            node = node.children.get(segment)!;
        }
        node.endpoints.push(endpoint);
    }
    return root;
}
