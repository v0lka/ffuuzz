import type { ConfigResponse, RuntimeSettings } from "@/types/api";

// Disabled local settings keep UI checks independent of any installed model.
export const configFixture: ConfigResponse = {
    revision: "config-revision-1",
    api_address: "127.0.0.1:8081", proxy_address: "127.0.0.1:8080", database_uri: "", artifact_dir: "artifacts",
    req_timeout: "3s", shutdown_timeout: "10s", workers: 8, rps: 50, max_body_bytes: 1048576, tls_skip_verify: false,
    runtime: { max_workers: 32, rps: 200 },
    tls: { min_version: "1.2", handshake_timeout: "10s", disable_session_tickets: false },
    cert_cache: { max_entries: 100, memory_only: true, cert_dir: "certs" },
    llm: { enabled: false, provider: "openai", api_key: "", base_url: "http://127.0.0.1:1234/v1", model: "openai/gpt-oss-20b", max_tokens: 1024, context_tokens: 8192, context_preflight: "estimate", timeout: "30s" },
};

// Startup observations stay fixed when an editable file changes.
export const runtimeSettingsFixture: RuntimeSettings = {
    restart_required: true,
    fields: {
        workers: { effective: "8", source: "default" },
        "llm.model": { effective: "openai/gpt-oss-20b", source: "file" },
        "llm.context_tokens": { effective: "8192", source: "default" },
        "llm.context_preflight": { effective: "estimate", source: "default" },
        "llm.base_url": { effective: "http://127.0.0.1:1234/v1", source: "environment" },
        "llm.api_key": { effective: "••••••••", source: "file", redacted: true },
        database_uri: { effective: "••••••••", source: "environment", redacted: true },
    },
};
