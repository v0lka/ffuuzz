import { useMemo, useState } from "react";
import type { EndpointCoverage as Coverage } from "@/types/visualization";
import { coverageState, coverageTree, endpointKey, type CoverageNode } from "@/utils/visualization";

function EndpointRow({ endpoint }: { endpoint: Coverage }) {
    const state = coverageState(endpoint);
    return (
        <div
            className={`rounded px-3 py-2 text-xs space-y-1 border-l-4 ${state === "Not sent" ? "border-base-300 bg-base-200" : state === "Findings" ? "border-warning bg-warning/10" : "border-success bg-success/10"}`}
        >
            <p className="font-mono break-all">
                {endpointKey(endpoint)} <span className="font-sans font-semibold">· {state}</span>
            </p>
            <p>
                Primary requests: {endpoint.requests_sent} · Mutated requests: {endpoint.mutations_applied} · Findings:{" "}
                {endpoint.findings} · Errors: {endpoint.errors}
            </p>
        </div>
    );
}
function Branch({ node }: { node: CoverageNode }) {
    return (
        <ul className="space-y-2">
            {node.endpoints.map((endpoint) => (
                <li key={endpointKey(endpoint)}>
                    <EndpointRow endpoint={endpoint} />
                </li>
            ))}
            {[...node.children.values()]
                .sort((a, b) => a.label.localeCompare(b.label))
                .map((child) => (
                    <li key={child.label}>
                        <details open className="border-l border-base-300 pl-3">
                            <summary className="cursor-pointer font-mono text-xs mb-2 break-all">
                                /{child.label}
                            </summary>
                            <Branch node={child} />
                        </details>
                    </li>
                ))}
        </ul>
    );
}

// Seed inventory is visible, but only a sent primary request marks coverage.
export function EndpointCoverage({ endpoints, truncated }: { endpoints: Coverage[]; truncated: boolean }) {
    const [search, setSearch] = useState("");
    const [view, setView] = useState<"tree" | "table">("tree");
    const filtered = useMemo(
        () => endpoints.filter((endpoint) => endpointKey(endpoint).toLowerCase().includes(search.toLowerCase())),
        [endpoints, search],
    );
    const tree = useMemo(() => coverageTree(filtered), [filtered]);
    return (
        <section aria-label="Endpoint coverage" className="space-y-3">
            <h3 className="font-semibold">Endpoint coverage</h3>
            <p className="text-xs opacity-70">
                {endpoints.filter((endpoint) => endpoint.requests_sent > 0).length} / {endpoints.length} retained
                endpoints tested. Counts cover primary candidate requests only; controls and reproductions are excluded.
                Mutations counts sent requests with operators.
            </p>
            {truncated && (
                <p role="status" className="text-warning text-sm">
                    Endpoint coverage is truncated to the retained endpoint limit; this is not the complete target
                    inventory.
                </p>
            )}
            <div className="flex gap-2 items-center flex-wrap">
                <label className="text-xs">
                    Filter endpoints
                    <input
                        className="input input-sm ml-2"
                        aria-label="Filter endpoints"
                        value={search}
                        onChange={(event) => setSearch(event.target.value)}
                    />
                </label>
                <div className="join">
                    <button
                        className="btn btn-sm join-item"
                        aria-pressed={view === "tree"}
                        onClick={() => setView("tree")}
                    >
                        Tree
                    </button>
                    <button
                        className="btn btn-sm join-item"
                        aria-pressed={view === "table"}
                        onClick={() => setView("table")}
                    >
                        Table
                    </button>
                </div>
            </div>
            {!filtered.length ? (
                <p className="text-sm opacity-70">
                    {endpoints.length ? "No endpoints match this filter." : "No endpoint measurements retained."}
                </p>
            ) : view === "tree" ? (
                <Branch node={tree} />
            ) : (
                <div className="overflow-auto">
                    <table className="table table-sm" aria-label="Endpoint coverage counts">
                        <thead>
                            <tr>
                                <th>Endpoint</th>
                                <th>Coverage</th>
                                <th>Primary requests</th>
                                <th>Mutated requests</th>
                                <th>Findings</th>
                                <th>Errors</th>
                            </tr>
                        </thead>
                        <tbody>
                            {filtered.map((endpoint) => (
                                <tr key={endpointKey(endpoint)}>
                                    <th scope="row" className="font-mono break-all">
                                        {endpointKey(endpoint)}
                                    </th>
                                    <td>{coverageState(endpoint)}</td>
                                    <td>{endpoint.requests_sent}</td>
                                    <td>{endpoint.mutations_applied}</td>
                                    <td>{endpoint.findings}</td>
                                    <td>{endpoint.errors}</td>
                                </tr>
                            ))}
                        </tbody>
                    </table>
                </div>
            )}
        </section>
    );
}
