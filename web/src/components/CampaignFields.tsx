import { Link } from "react-router-dom";
import type { AnomalyConfig, CampaignConfig, RecordingSession, TriageConfig } from "@/types/api";
import { ActionError } from "./ActionError";
import { RecordingPicker } from "./RecordingPicker";

export interface RecordingFieldsProps {
    recordings: RecordingSession[];
    recordingsError?: Error | null;
    hasMoreRecordings?: boolean;
    loadingMoreRecordings?: boolean;
    onLoadMoreRecordings?: () => void;
    onRetryRecordings?: () => void;
}

// Creation and editing use the same fields without owning a second config schema.
export function CampaignRecordingFields({
    name,
    onNameChange,
    recordingIDs,
    onToggle,
    ...props
}: RecordingFieldsProps & {
    name: string;
    onNameChange: (name: string) => void;
    recordingIDs: string[];
    onToggle: (id: string) => void;
}) {
    const unclassified = props.recordings.filter(
        (recording) => recordingIDs.includes(recording.id) && recording.kind === "unclassified",
    );
    const unloaded = recordingIDs.filter((id) => !props.recordings.some((recording) => recording.id === id));
    return (
        <div className="card bg-base-200">
            <div className="card-body p-4 space-y-3">
                <h2 className="font-semibold">Recordings</h2>
                <label className="text-sm">
                    Campaign name
                    <input
                        aria-label="Campaign name"
                        type="text"
                        maxLength={255}
                        required
                        className="input input-bordered w-full mt-2"
                        value={name}
                        onChange={(event) => onNameChange(event.target.value)}
                    />
                </label>
                <p className="text-xs opacity-70">
                    Independent examples test each request separately. Scenarios replay ordered steps as one session.
                    Selected: {recordingIDs.length}.
                </p>
                <div className="border border-base-300 rounded-box p-2">
                    <RecordingPicker
                        recordings={props.recordings}
                        selectedIDs={recordingIDs}
                        onToggle={onToggle}
                        label="Available seed recordings"
                        hasMore={props.hasMoreRecordings}
                        showPurposeLink
                        empty={
                            !props.recordingsError && (
                                <p className="text-sm opacity-70">
                                    No recordings available.{" "}
                                    <Link className="link" to="/recordings">
                                        Import recordings
                                    </Link>{" "}
                                    to get started.
                                </p>
                            )
                        }
                    />
                </div>
                {unclassified.length > 0 && (
                    <div role="alert" className="text-sm space-y-2">
                        <p>
                            {unclassified.length} selected recording(s) need a purpose before the campaign can start.
                            Choose a purpose on each recording, then refresh this list. You can save the campaign first.
                        </p>
                        {props.onRetryRecordings && (
                            <button type="button" className="btn btn-outline btn-xs" onClick={props.onRetryRecordings}>
                                Refresh recording purposes
                            </button>
                        )}
                    </div>
                )}
                {unloaded.length > 0 && (
                    <details className="text-xs">
                        <summary className="cursor-pointer">
                            Selected recordings outside the loaded page ({unloaded.length})
                        </summary>
                        <ul className="max-h-32 overflow-auto space-y-1 mt-2">
                            {unloaded.map((id) => (
                                <li key={id}>
                                    <Link
                                        className="link font-mono break-all"
                                        to={`/recordings/${encodeURIComponent(id)}`}
                                        target="_blank"
                                        rel="noreferrer"
                                    >
                                        {id} — review purpose
                                    </Link>
                                </li>
                            ))}
                        </ul>
                    </details>
                )}
                <ActionError error={props.recordingsError} action="Could not load recordings" />
                {props.recordingsError && props.onRetryRecordings && (
                    <button type="button" className="btn btn-sm" onClick={props.onRetryRecordings}>
                        Retry recordings
                    </button>
                )}
                {props.hasMoreRecordings && (
                    <button
                        type="button"
                        className="btn btn-sm"
                        disabled={props.loadingMoreRecordings}
                        onClick={props.onLoadMoreRecordings}
                    >
                        {props.loadingMoreRecordings ? "Loading…" : "Load more recordings"}
                    </button>
                )}
            </div>
        </div>
    );
}

const limitFields: {
    key: "workers" | "rps" | "max_tests" | "duration_sec" | "req_timeout_ms";
    label: string;
    min: number;
    max: number;
}[] = [
    { key: "workers", label: "Workers", min: 1, max: 128 },
    { key: "rps", label: "RPS", min: 1, max: 10000 },
    { key: "max_tests", label: "Max Tests (0=unlimited)", min: 0, max: 10000000 },
    { key: "duration_sec", label: "Duration (sec, 0=unlimited)", min: 0, max: 86400 },
    { key: "req_timeout_ms", label: "Request Timeout (ms)", min: 1, max: 120000 },
];

export function CampaignTargetFields({
    config,
    onChange,
    onTargetChange,
}: {
    config: CampaignConfig;
    onChange: (config: CampaignConfig) => void;
    onTargetChange: (target: string) => void;
}) {
    return (
        <div className="card bg-base-200">
            <div className="card-body p-4 space-y-4">
                <h2 className="font-semibold">Target and limits</h2>
                <label className="text-sm">
                    Target base URL
                    <input
                        aria-label="Target base URL"
                        type="url"
                        required
                        maxLength={8192}
                        pattern="https?://.+"
                        className="input input-bordered w-full mt-2"
                        value={config.target.base_url ?? ""}
                        onChange={(event) => onTargetChange(event.target.value)}
                    />
                </label>
                <p className="text-xs opacity-70">
                    The selected recording suggests an origin. Confirm the target before replaying requests.
                </p>
                <div className="grid sm:grid-cols-2 gap-3">
                    {limitFields.map((field) => (
                        <label key={field.key} className="text-xs">
                            {field.label}
                            <input
                                aria-label={field.label}
                                type="number"
                                required
                                min={field.min}
                                max={field.max}
                                step={1}
                                className="input input-bordered input-sm w-full mt-1"
                                value={config.limits[field.key]}
                                onChange={(event) =>
                                    onChange({
                                        ...config,
                                        limits: { ...config.limits, [field.key]: Number(event.target.value) },
                                    })
                                }
                            />
                        </label>
                    ))}
                </div>
            </div>
        </div>
    );
}

export function CampaignDetectorFields({
    config,
    onChange,
    regexText,
    onRegexChange,
}: {
    config: AnomalyConfig;
    onChange: (config: AnomalyConfig) => void;
    regexText: string;
    onRegexChange: (text: string) => void;
}) {
    return (
        <div className="card bg-base-200">
            <div className="card-body p-4 space-y-3">
                <h2 className="font-semibold">Anomaly Detection</h2>
                <label className="flex items-center gap-2 text-sm">
                    <input
                        type="checkbox"
                        className="toggle toggle-sm"
                        checked={config.detect_5xx}
                        onChange={(event) => onChange({ ...config, detect_5xx: event.target.checked })}
                    />
                    Detect 5xx errors
                </label>
                <div className="grid sm:grid-cols-2 gap-2">
                    {(
                        [
                            ["detect_status_code_changes", "Status code changes"],
                            ["detect_response_size", "Response size changes"],
                            ["detect_header_changes", "Header changes"],
                            ["detect_diff", "Response structure differences"],
                            ["detect_connection_resets", "Connection errors"],
                            ["detect_redirects", "Open redirects"],
                            ["detect_reflections", "Reflected inputs"],
                        ] as const
                    ).map(([key, label]) => (
                        <label key={key} className="flex items-center gap-2 text-sm">
                            <input
                                type="checkbox"
                                className="checkbox checkbox-sm"
                                checked={!!config[key]}
                                onChange={(event) => onChange({ ...config, [key]: event.target.checked })}
                            />
                            {label}
                        </label>
                    ))}
                </div>
                <label className="text-xs">
                    Latency Multiplier
                    <input
                        aria-label="Latency Multiplier"
                        type="number"
                        required
                        min={0}
                        step="0.5"
                        className="input input-bordered input-sm w-32 block mt-1"
                        value={config.latency_multiplier}
                        onChange={(event) => onChange({ ...config, latency_multiplier: Number(event.target.value) })}
                    />
                </label>
                <label className="text-xs">
                    Regex Patterns (one per line)
                    <textarea
                        aria-label="Regex Patterns (one per line)"
                        className="textarea textarea-bordered w-full text-xs font-mono mt-1"
                        rows={3}
                        value={regexText}
                        onChange={(event) => onRegexChange(event.target.value)}
                    />
                </label>
            </div>
        </div>
    );
}

export function CampaignTriageFields({
    config,
    onChange,
}: {
    config: TriageConfig;
    onChange: (config: TriageConfig) => void;
}) {
    return (
        <div className="card bg-base-200">
            <div className="card-body p-4 space-y-3">
                <h2 className="font-semibold">Triage</h2>
                <label className="text-xs">
                    Confirmation Runs
                    <input
                        aria-label="Confirmation Runs"
                        type="number"
                        required
                        min={0}
                        max={20}
                        step={1}
                        className="input input-bordered input-sm w-32 block mt-1"
                        value={config.confirm_runs}
                        onChange={(event) => onChange({ ...config, confirm_runs: Number(event.target.value) })}
                    />
                </label>
                <label className="flex items-center gap-2 text-sm">
                    <input
                        type="checkbox"
                        className="toggle toggle-sm"
                        checked={config.enable_minimization}
                        onChange={(event) => onChange({ ...config, enable_minimization: event.target.checked })}
                    />
                    Enable minimization
                </label>
            </div>
        </div>
    );
}
