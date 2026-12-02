import { ApiClientError } from "@/api/client";
import { ActionError } from "@/components/ActionError";
import { ErrorAlert } from "@/components/ErrorAlert";
import { isDesktop } from "@/desktop";
import type { ConfigResponse, ConfigUpdateRequest } from "@/types/api";
import { configPatch } from "@/utils/configPatch";
import { durationError } from "@/utils/duration";
import { localLLMPatchErrors } from "@/utils/localLLM";
import { useCallback, useState } from "react";
import { ConfigField, ConfigSection, NumberField, SelectField, TextField, ToggleField } from "./ConfigFields";
import { ConfigModelsSection } from "./ConfigModelsSection";
import { UnsavedChangesWarning } from "./UnsavedChangesWarning";

interface Props {
    config: ConfigResponse;
    isPending: boolean;
    saveDisabled?: boolean;
    submitError: Error | null;
    onSave: (values: ConfigUpdateRequest) => void;
    onEdit?: () => void;
}

type Errors = Record<string, string>;
type ConfigDraft = Omit<ConfigResponse, "revision">;

// Same-type root fields use literal keys, keeping edits checked by the draft type.
const addressFields = [
    { field: "api_address", label: "API Address", helper: "e.g. :8081 or 0.0.0.0:8081" },
    { field: "proxy_address", label: "Proxy Address", helper: "e.g. :8080 or 0.0.0.0:8080" },
] as const;
const timeoutFields = [
    { field: "req_timeout", label: "Request Timeout", helper: "Per HTTP request timeout" },
    { field: "shutdown_timeout", label: "Shutdown Timeout", helper: "Graceful shutdown wait" },
] as const;

// Numeric performance fields also share bounds and validation.
const performanceFields = [
    { field: "max_body_bytes", label: "Max Body Bytes", helper: "Max response body to record (> 0)" },
] as const;
const processLimitFields = [
    { field: "max_workers", label: "Process workers", max: 1024 },
    { field: "rps", label: "Process RPS", max: 100000 },
] as const;

export default function ConfigForm({ config, isPending, saveDisabled = false, submitError, onSave, onEdit }: Props) {
    // Pin the source revision; refetches cannot silently rebase an active draft.
    const [baseline] = useState(() => structuredClone(config));
    // Immutable leaf edits preserve the baseline; replacement secrets stay in memory only.
    const [draft, setDraft] = useState<ConfigDraft>(() => ({ ...baseline, llm: { ...baseline.llm, api_key: "" } }));
    const setField = <K extends keyof ConfigDraft>(field: K, value: ConfigDraft[K]) =>
        setDraft((previous) => ({ ...previous, [field]: value }));
    const setSectionField = <S extends "runtime" | "tls" | "cert_cache" | "llm", K extends keyof ConfigDraft[S]>(
        section: S,
        field: K,
        value: ConfigDraft[S][K],
    ) => setDraft((previous) => ({ ...previous, [section]: { ...previous[section], [field]: value } }));
    const llmApiKeySet = baseline.llm.api_key !== "";
    const [removeAPIKey, setRemoveAPIKey] = useState(false);

    const [errors, setErrors] = useState<Errors>({});
    const llmErrors = localLLMPatchErrors(baseline.llm, draft.llm);
    // Unchanged literal durations may be file references; validate only newly assigned strings.
    const baselineDurations: Record<string, string> = {
        req_timeout: baseline.req_timeout,
        shutdown_timeout: baseline.shutdown_timeout,
        "tls.handshake_timeout": baseline.tls.handshake_timeout,
        "llm.timeout": baseline.llm.timeout,
    };
    const durationErrors = Object.fromEntries(
        Object.entries({
            req_timeout: draft.req_timeout,
            shutdown_timeout: draft.shutdown_timeout,
            "tls.handshake_timeout": draft.tls.handshake_timeout,
            "llm.timeout": draft.llm.timeout,
        })
            .filter(([field, value]) => value !== baselineDurations[field])
            .map(([field, value]) => [field, durationError(value, field)])
            .filter((entry): entry is [string, string] => !!entry[1]),
    );

    const setFieldError = useCallback((field: string, msg: string) => {
        setErrors((prev) => {
            const next = { ...prev };
            if (msg) {
                next[field] = msg;
            } else {
                delete next[field];
            }
            return next;
        });
    }, []);

    // Validation on blur
    const validatePositive = useCallback(
        (field: string, value: number, minimum = 1) => {
            if (!Number.isInteger(value) || value < minimum) {
                setFieldError(field, minimum === 0 ? "Must be a nonnegative integer" : "Must be a positive integer");
            } else {
                setFieldError(field, "");
            }
        },
        [setFieldError],
    );

    // Build a leaf patch without copying masked secrets or untouched settings.
    const req = configPatch(baseline, draft);
    if (removeAPIKey) req.llm = { ...req.llm, api_key: "" };
    if (isDesktop()) {
        delete req.database_uri;
        delete req.api_address;
        delete req.artifact_dir;
        if (req.cert_cache) {
            delete req.cert_cache.cert_dir;
            delete req.cert_cache.memory_only;
            if (!Object.keys(req.cert_cache).length) delete req.cert_cache;
        }
    }
    const dirty = Object.keys(req).some((field) => field !== "expected_revision");
    const handleSave = () => {
        if (isPending || saveDisabled || !dirty || hasErrors) return;
        onSave(req);
    };

    // Parse server-side validation errors and map to form fields
    const serverErrors = (() => {
        if (submitError instanceof ApiClientError && submitError.code === "VALIDATION_FAILED") {
            return submitError.fields ?? null;
        }
        return null;
    })();

    // Merge server errors into local errors display
    const processErrors = Object.fromEntries(
        processLimitFields
            .filter(
                ({ field, max }) =>
                    !Number.isInteger(draft.runtime[field]) || draft.runtime[field] < 1 || draft.runtime[field] > max,
            )
            .map(({ field, max }) => [`runtime.${field}`, `Must be an integer between 1 and ${max}`]),
    );
    const displayErrors = { ...errors, ...llmErrors, ...durationErrors, ...processErrors };
    if (serverErrors) {
        for (const fe of serverErrors) {
            displayErrors[fe.field] = fe.message;
        }
    }

    const hasErrors = Object.keys(displayErrors).length > 0;

    return (
        <>
            <UnsavedChangesWarning when={dirty} />
            <form
                autoComplete="off"
                onChange={onEdit}
                onSubmit={(e) => {
                    e.preventDefault();
                    handleSave();
                }}
                className="space-y-6"
            >
                {/* Global errors */}
                {submitError && !serverErrors && (
                    <ActionError error={submitError} action="Failed to save configuration" />
                )}
                {serverErrors && (
                    <ErrorAlert
                        message="Some configuration values are invalid (VALIDATION_FAILED). See fields below for details."
                        requestId={submitError instanceof ApiClientError ? submitError.requestId : undefined}
                    />
                )}

                <fieldset disabled={isPending} className="space-y-6 min-w-0">
                    <section
                        id="settings-application"
                        aria-labelledby="settings-application-title"
                        className="ff-settings-section space-y-5"
                    >
                        <div>
                            <h2 id="settings-application-title" className="text-lg font-semibold">
                                Application
                            </h2>
                            <p className="text-sm opacity-70 mt-1">
                                Saved addresses, storage, performance and TLS settings.
                            </p>
                        </div>
                        {/* Server */}
                        <ConfigSection title="Server Addresses">
                            {addressFields.map(({ field, label, helper }) => (
                                <ConfigField key={field} label={label} helper={helper} error={displayErrors[field]}>
                                    {isDesktop() && field === "api_address" ? (
                                        <p className="text-sm">
                                            Managed by FFUUZZ. The interface is available only on this computer.
                                        </p>
                                    ) : (
                                        <TextField
                                            label={label}
                                            value={draft[field]}
                                            onChange={(value) => setField(field, value)}
                                            error={displayErrors[field]}
                                        />
                                    )}
                                </ConfigField>
                            ))}
                        </ConfigSection>

                        {/* Database */}
                        <ConfigSection title="Database">
                            {isDesktop() ? (
                                <p className="text-sm md:col-span-2">
                                    FFUUZZ manages its own local PostgreSQL database. Your saved data stays in this
                                    application profile. No database setup is needed.
                                </p>
                            ) : (
                                <ConfigField
                                    label="PostgreSQL URI"
                                    helper="Saved connection details are hidden. Enter a complete PostgreSQL URI to replace them."
                                    error={displayErrors.database_uri}
                                >
                                    <TextField
                                        label="PostgreSQL URI"
                                        value={draft.database_uri}
                                        onChange={(value) => setField("database_uri", value)}
                                        error={displayErrors.database_uri}
                                        placeholder="postgres://ffuuzz:ffuuzz@localhost:5432/ffuuzz?sslmode=disable"
                                    />
                                </ConfigField>
                            )}
                        </ConfigSection>

                        {/* Storage */}
                        <ConfigSection title="Storage">
                            {isDesktop() ? (
                                <p className="text-sm md:col-span-2">
                                    Artifacts are stored in this FFUUZZ profile. Their location is managed by the
                                    application.
                                </p>
                            ) : (
                                <ConfigField
                                    label="Artifact Directory"
                                    helper="Directory for campaign artifacts"
                                    error={displayErrors.artifact_dir}
                                >
                                    <TextField
                                        label="Artifact Directory"
                                        value={draft.artifact_dir}
                                        onChange={(value) => setField("artifact_dir", value)}
                                        error={displayErrors.artifact_dir}
                                    />
                                </ConfigField>
                            )}
                        </ConfigSection>

                        {/* Performance */}
                        <ConfigSection title="Performance">
                            <p className="text-sm opacity-70 md:col-span-2">
                                Process caps are shared across campaigns and apply after restart. Each campaign keeps
                                its own additional worker and RPS limits.
                            </p>
                            {processLimitFields.map(({ field, label, max }) => (
                                <ConfigField key={field} label={label} error={displayErrors[`runtime.${field}`]}>
                                    <NumberField
                                        label={label}
                                        value={draft.runtime[field]}
                                        min={1}
                                        max={max}
                                        onChange={(value) => setSectionField("runtime", field, value)}
                                        error={displayErrors[`runtime.${field}`]}
                                    />
                                </ConfigField>
                            ))}
                            {timeoutFields.map(({ field, label, helper }) => (
                                <ConfigField key={field} label={label} helper={helper} error={displayErrors[field]}>
                                    <TextField
                                        label={label}
                                        value={draft[field]}
                                        onChange={(value) => setField(field, value)}
                                        error={displayErrors[field]}
                                    />
                                </ConfigField>
                            ))}
                            {performanceFields.map(({ field, label, helper }) => (
                                <ConfigField key={field} label={label} helper={helper} error={displayErrors[field]}>
                                    <NumberField
                                        label={label}
                                        value={draft[field]}
                                        onChange={(value) => setField(field, value)}
                                        onBlur={() => validatePositive(field, draft[field])}
                                        error={displayErrors[field]}
                                        min={1}
                                    />
                                </ConfigField>
                            ))}
                        </ConfigSection>

                        {/* TLS */}
                        <ConfigSection title="TLS Settings">
                            <ConfigField label="Skip TLS Verify" helper="Skip upstream certificate verification">
                                <ToggleField
                                    label="Skip TLS Verify"
                                    checked={draft.tls_skip_verify}
                                    onChange={(value) => setField("tls_skip_verify", value)}
                                />
                            </ConfigField>
                            <ConfigField label="Min TLS Version" error={displayErrors["tls.min_version"]}>
                                <SelectField
                                    value={draft.tls.min_version}
                                    onChange={(value) => setSectionField("tls", "min_version", value)}
                                    options={[
                                        { value: "1.2", label: "TLS 1.2" },
                                        { value: "1.3", label: "TLS 1.3" },
                                    ]}
                                    error={displayErrors["tls.min_version"]}
                                />
                            </ConfigField>
                            <ConfigField label="Handshake Timeout" error={displayErrors["tls.handshake_timeout"]}>
                                <TextField
                                    label="Handshake Timeout"
                                    value={draft.tls.handshake_timeout}
                                    onChange={(v) => setSectionField("tls", "handshake_timeout", v)}
                                    error={displayErrors["tls.handshake_timeout"]}
                                />
                            </ConfigField>
                            <ConfigField label="Disable Session Tickets" helper="RFC 5077 forward secrecy">
                                <ToggleField
                                    label="Disable Session Tickets"
                                    checked={draft.tls.disable_session_tickets}
                                    onChange={(v) => setSectionField("tls", "disable_session_tickets", v)}
                                />
                            </ConfigField>
                        </ConfigSection>

                        {/* Certificate Cache */}
                        <ConfigSection title="Certificate Cache">
                            <ConfigField
                                label="Max Entries"
                                helper="LRU cache size (>= 0)"
                                error={displayErrors["cert_cache.max_entries"]}
                            >
                                <NumberField
                                    label="Max Cache Entries"
                                    value={draft.cert_cache.max_entries}
                                    onChange={(v) => setSectionField("cert_cache", "max_entries", v)}
                                    onBlur={() =>
                                        validatePositive("cert_cache.max_entries", draft.cert_cache.max_entries, 0)
                                    }
                                    error={displayErrors["cert_cache.max_entries"]}
                                    min={0}
                                />
                            </ConfigField>
                            {isDesktop() ? (
                                <p className="text-sm">
                                    Certificates are stored privately in this FFUUZZ profile and reused when you reopen
                                    the application.
                                </p>
                            ) : (
                                <>
                                    <ConfigField
                                        label="Memory Only"
                                        helper="Keep the root CA and its key only in memory. Each restart creates a new CA that test clients must trust. Leaf certificates are always cached in memory."
                                    >
                                        <ToggleField
                                            label="Memory Only"
                                            checked={draft.cert_cache.memory_only}
                                            onChange={(v) => setSectionField("cert_cache", "memory_only", v)}
                                        />
                                    </ConfigField>
                                    <ConfigField
                                        label="Cert Directory"
                                        helper="Directory for the persisted root CA certificate and private key"
                                    >
                                        <TextField
                                            label="Cert Directory"
                                            value={draft.cert_cache.cert_dir}
                                            onChange={(v) => setSectionField("cert_cache", "cert_dir", v)}
                                        />
                                    </ConfigField>
                                </>
                            )}
                        </ConfigSection>
                    </section>

                    <ConfigModelsSection
                        llm={draft.llm}
                        onChange={(field, value) => setSectionField("llm", field, value)}
                        displayErrors={displayErrors}
                        removeAPIKey={removeAPIKey}
                        onToggleAPIKeyRemoval={() => {
                            setRemoveAPIKey((previous) => !previous);
                            onEdit?.();
                        }}
                        onCancelAPIKeyRemoval={() => {
                            setRemoveAPIKey(false);
                            onEdit?.();
                        }}
                        llmApiKeySet={llmApiKeySet}
                        validatePositive={validatePositive}
                    />

                    {/* One submit action covers the unchanged shared draft and source revision. */}
                    <div className="ff-settings-save">
                        <button
                            type="submit"
                            className="btn btn-primary"
                            disabled={isPending || saveDisabled || hasErrors || !dirty}
                        >
                            {isPending && <span className="loading loading-spinner loading-xs" />}
                            Save Configuration
                        </button>
                        <p className="text-sm opacity-60">
                            Changes are written to the <code className="text-xs">.env</code> file and take effect on
                            next server restart.
                        </p>
                    </div>
                </fieldset>
            </form>
        </>
    );
}
