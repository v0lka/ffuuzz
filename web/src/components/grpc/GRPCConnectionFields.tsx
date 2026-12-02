import type { GRPCTLS } from "@/types/grpc";

// Draft credentials stay in component memory and are cleared after acceptance.
export interface GRPCConnectionDraft {
    target: string;
    metadata: string;
    tls: GRPCTLS;
    timeout: number;
}
export const emptyGRPCConnection = (): GRPCConnectionDraft => ({ target: "", metadata: "{}", tls: {}, timeout: 5000 });
export function GRPCTLSFields({ value, onChange }: { value: GRPCTLS; onChange: (value: GRPCTLS) => void }) {
    // Clearing an optional field matches the server's omitted-field encoding.
    const change = (key: keyof GRPCTLS, pem: string) => {
        const next = { ...value };
        if (pem) next[key] = pem;
        else delete next[key];
        onChange(next);
    };
    return (
        <details className="border border-base-300 rounded-box p-3 space-y-3">
            <summary className="font-semibold text-sm cursor-pointer">TLS and client certificate</summary>
            <p className="text-xs opacity-70">
                HTTPS verifies the server certificate and hostname. Inline CA/certificate: at most 32 KiB each; client
                key: 16 KiB. No server file paths. Fresh client keys are required for later replay and reproduction.
            </p>
            {(
                [
                    ["root_ca_pem", "Root CA PEM"],
                    ["client_cert_pem", "Client certificate PEM"],
                    ["client_key_pem", "Client key PEM"],
                ] as const
            ).map(([key, label]) => (
                <label key={key} className="block text-sm">
                    {label}
                    <textarea
                        aria-label={label}
                        autoComplete="off"
                        spellCheck={false}
                        rows={3}
                        className="textarea w-full font-mono text-xs"
                        value={value[key] ?? ""}
                        onChange={(event) => change(key, event.target.value)}
                    />
                </label>
            ))}
        </details>
    );
}
export function GRPCConnectionFields({
    value,
    onChange,
    metadata = true,
    optionalTarget = false,
}: {
    value: GRPCConnectionDraft;
    onChange: (value: GRPCConnectionDraft) => void;
    metadata?: boolean;
    optionalTarget?: boolean;
}) {
    return (
        <div className="space-y-3 min-w-0">
            <label className="block text-sm">
                {optionalTarget ? "Target origin override (optional)" : "Target origin"}
                <input
                    aria-label={optionalTarget ? "gRPC target override" : "gRPC target origin"}
                    type="url"
                    required={!optionalTarget}
                    maxLength={2048}
                    placeholder="https://api.example.test:443"
                    className="input w-full"
                    value={value.target}
                    onChange={(event) => onChange({ ...value, target: event.target.value })}
                />
            </label>
            <p className="text-xs opacity-70">
                Use http:// for plaintext HTTP/2 or https:// for TLS. Origin only: no paths, URL credentials, query or
                resolver schemes.
            </p>
            <label className="block text-sm">
                RPC timeout (ms)
                <input
                    aria-label="gRPC timeout (ms)"
                    type="number"
                    required
                    min={1}
                    max={30000}
                    className="input input-sm w-full"
                    value={value.timeout}
                    onChange={(event) => onChange({ ...value, timeout: Number(event.target.value) })}
                />
            </label>
            {metadata && (
                <details className="border border-base-300 rounded-box p-3 space-y-2">
                    <summary className="font-semibold text-sm cursor-pointer">Request metadata</summary>
                    <p className="text-xs opacity-70">
                        JSON object with lowercase keys and arrays of string values. Text is printable ASCII; -bin
                        values use padded base64. Up to 64 keys, 16 values per key, 16 KiB total. Drafts are never saved
                        in browser storage.
                    </p>
                    <textarea
                        aria-label="gRPC metadata JSON"
                        autoComplete="off"
                        spellCheck={false}
                        rows={4}
                        className="textarea w-full font-mono text-xs"
                        value={value.metadata}
                        onChange={(event) => onChange({ ...value, metadata: event.target.value })}
                    />
                </details>
            )}
            <GRPCTLSFields value={value.tls} onChange={(tls) => onChange({ ...value, tls })} />
        </div>
    );
}
