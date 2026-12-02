import { useRuntimeSettings } from "@/hooks/queries";
import type { ConfigResponse, SettingSource } from "@/types/api";

const sourceLabels: Record<SettingSource, string> = {
    default: "Default",
    file: "Configuration file",
    environment: "Environment variable",
    flag: "Startup option",
    runtime: "Runtime value",
};
const fieldLabels: Record<string, string> = {
    autopilot_enabled: "Enable Autopilot (startup only)",
    api_address: "API address",
    proxy_address: "Proxy address",
    database_uri: "Database connection",
    artifact_dir: "Artifact directory",
    req_timeout: "Request timeout",
    shutdown_timeout: "Shutdown timeout",
    workers: "Legacy workers (not a process cap)",
    rps: "Legacy RPS (not a process cap)",
    max_body_bytes: "Maximum body bytes",
    tls_skip_verify: "Skip TLS verification",
    "runtime.max_workers": "Process worker cap",
    "runtime.rps": "Process RPS cap",
    "tls.min_version": "Minimum TLS version",
    "tls.handshake_timeout": "TLS handshake timeout",
    "tls.disable_session_tickets": "Disable TLS session tickets",
    "cert_cache.max_entries": "Certificate cache size",
    "cert_cache.memory_only": "Keep certificates in memory",
    "cert_cache.cert_dir": "Certificate directory",
    "llm.enabled": "Enable AI",
    "llm.provider": "LLM provider",
    "llm.api_key": "LLM API key",
    "llm.base_url": "LLM base URL",
    "llm.model": "LLM model",
    "llm.response_format": "LLM response format",
    "llm.max_tokens": "LLM maximum tokens",
    "llm.context_tokens": "LLM loaded context tokens",
    "llm.context_preflight": "Autopilot context check",
    "llm.timeout": "LLM timeout",
};

// Compare persisted values, never unsaved drafts; secrets are withheld on both sides.
function savedValue(config: ConfigResponse, path: string): string | undefined {
    let value: unknown = config;
    for (const key of path.split(".")) {
        if (!value || typeof value !== "object" || !Object.prototype.hasOwnProperty.call(value, key)) return undefined;
        value = (value as Record<string, unknown>)[key];
    }
    return ["string", "number", "boolean"].includes(typeof value) ? String(value) : undefined;
}

export function RuntimeSettings({ saved }: { saved: ConfigResponse }) {
    const runtime = useRuntimeSettings();
    const entries = Object.entries(runtime.data?.fields ?? {});
    const hidden = (path: string, redacted?: boolean) =>
        redacted === true || path === "database_uri" || path === "llm.api_key";
    const differences = entries.filter(
        ([path, field]) =>
            !hidden(path, field.redacted) &&
            savedValue(saved, path) !== undefined &&
            savedValue(saved, path) !== field.effective,
    ).length;

    return (
        <section
            aria-label="Running configuration"
            className="border border-base-300 rounded-box p-4 space-y-3 min-w-0"
        >
            <div className="flex items-center justify-between gap-2 flex-wrap">
                <h2 className="font-semibold">Running configuration</h2>
                {runtime.data && (
                    <button
                        type="button"
                        className="btn btn-xs btn-ghost"
                        disabled={runtime.isFetching}
                        onClick={() => {
                            void runtime.refetch();
                        }}
                    >
                        Refresh running settings
                    </button>
                )}
            </div>
            <p className="text-sm opacity-70">
                The editor saves the configuration file. This snapshot shows the values used when this server started.
                Saving requires a server restart; environment variables and startup options can continue to override the
                file.
            </p>
            {runtime.isPending && (
                <p role="status" className="text-sm">
                    Loading running settings. The file editor remains available above.
                </p>
            )}
            {runtime.error && (
                <div className="space-y-2">
                    <p role="status" className="text-sm text-warning">
                        Running settings are unavailable. The saved file remains editable.
                    </p>
                    <button
                        type="button"
                        className="btn btn-sm btn-outline"
                        disabled={runtime.isFetching}
                        onClick={() => {
                            void runtime.refetch();
                        }}
                    >
                        Retry running settings
                    </button>
                </div>
            )}
            {runtime.data &&
                (entries.length ? (
                    <details className="group">
                        <summary className="cursor-pointer text-sm font-medium">
                            Compare saved and running values{differences > 0 ? ` · ${differences} different` : ""}
                        </summary>
                        <div className="overflow-x-auto mt-3">
                            <table className="table table-sm" aria-label="Saved and running settings">
                                <thead>
                                    <tr>
                                        <th>Setting</th>
                                        <th>Saved in file</th>
                                        <th>Running value</th>
                                        <th>Source at startup</th>
                                    </tr>
                                </thead>
                                <tbody>
                                    {entries.map(([path, field]) => {
                                        const secret = hidden(path, field.redacted),
                                            stored = secret ? undefined : savedValue(saved, path);
                                        const differs = !secret && stored !== undefined && stored !== field.effective;
                                        return (
                                            <tr key={path}>
                                                <th scope="row" className="whitespace-normal">
                                                    {fieldLabels[path] ?? path}
                                                </th>
                                                <td className="max-w-56 break-all">
                                                    {secret
                                                        ? "Hidden"
                                                        : stored === undefined
                                                          ? "Not recorded"
                                                          : stored || "Empty"}
                                                </td>
                                                <td className="max-w-56 break-all">
                                                    {secret ? "Hidden" : field.effective || "Empty"}
                                                    {differs && (
                                                        <span className="block text-xs text-warning">
                                                            Different from file
                                                        </span>
                                                    )}
                                                    {field.fallback && (
                                                        <span className="block text-xs text-warning">
                                                            Default value used
                                                        </span>
                                                    )}
                                                </td>
                                                <td className="whitespace-normal">{sourceLabels[field.source]}</td>
                                            </tr>
                                        );
                                    })}
                                </tbody>
                            </table>
                        </div>
                    </details>
                ) : (
                    <p role="status" className="text-sm">
                        No running settings were recorded. The saved file remains editable.
                    </p>
                ))}
        </section>
    );
}
