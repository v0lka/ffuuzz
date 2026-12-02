import { useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import {
    cancelLocalModel,
    getLocalModel,
    localModelKey,
    prepareLocalModel,
    unloadLocalModel,
    type LocalModelPurpose,
} from "@/api/localModel";
import type { LocalModelSetup, LocalModelStatus } from "@/types/control-api.generated";
import { ActionError } from "./ActionError";

const busyStates = new Set([
    "preparing",
    "downloading_model",
    "verifying_model",
    "downloading_runtime",
    "installing_runtime",
    "loading",
    "unloading",
]);
const labels: Record<string, string> = {
    not_prepared: "Not prepared",
    preparing: "Preparing",
    downloading_model: "Downloading model",
    verifying_model: "Checking model SHA-256",
    downloading_runtime: "Downloading engine",
    installing_runtime: "Installing engine",
    loading: "Loading model into memory",
    ready: "Ready",
    stopped: "Prepared · not loaded",
    cancelled: "Preparation cancelled",
    error: "Needs attention",
    unloading: "Unloading",
};

// Mounted only in Settings. No onboarding, scanning, download or launch on read.
export function LocalModelSettings({ purpose = "chat" }: { purpose?: LocalModelPurpose }) {
    const embeddings = purpose === "embeddings";
    const queryKey = embeddings ? [...localModelKey, purpose] : localModelKey;
    const client = useQueryClient();
    const [source, setSource] = useState("existing");
    const [path, setPath] = useState("");
    const status = useQuery({
        queryKey,
        queryFn: ({ signal }) => getLocalModel(signal, purpose),
        retry: false,
        refetchInterval: (query) => (query.state.data && busyStates.has(query.state.data.state) ? 1000 : false),
    });
    const update = (next: LocalModelStatus) => client.setQueryData(queryKey, next);
    const prepare = useMutation({
        mutationFn: (req: LocalModelSetup) => prepareLocalModel(req, purpose),
        retry: false,
        onSuccess: update,
    });
    const cancel = useMutation({ mutationFn: () => cancelLocalModel(purpose), retry: false, onSuccess: update });
    const unload = useMutation({ mutationFn: () => unloadLocalModel(purpose), retry: false, onSuccess: update });
    const current = status.data;
    const busy = !!current && busyStates.has(current.state);
    const pending = prepare.isPending || cancel.isPending || unload.isPending;
    const model = current?.models?.[0];

    return (
        <section aria-label="Local model preparation" className="rounded-box border border-base-300 p-4 space-y-4">
            <h2 className="text-lg font-semibold">
                {embeddings ? "Prepare Qwen embeddings" : "Prepare the FFUUZZ engine"}
            </h2>
            {embeddings ? (
                <p className="text-sm">
                    Prepare this optional model to compare HTTP response content. FFUUZZ loads it locally when a
                    campaign uses the detector.
                </p>
            ) : (
                <p className="text-sm">
                    Optional. Select “FFUUZZ engine” in AI connection settings and save, then restart FFUUZZ to use it.
                    Preparation below runs only when you press its button. A local or cloud external server uses its own
                    model and does not start this engine.
                </p>
            )}
            <ActionError error={status.error} action="Could not read local model status" />
            <button
                type="button"
                className="btn btn-ghost btn-sm"
                disabled={status.isFetching}
                onClick={() => {
                    void status.refetch();
                }}
            >
                Refresh engine status
            </button>
            {current && (
                <>
                    <p role="status">{labels[current.state] || current.state}</p>
                    {!current.supported && (
                        <p>
                            {embeddings
                                ? "Managed embeddings currently require macOS with Apple Silicon."
                                : "This reviewed engine currently supports macOS with Apple Silicon. Use an external server (local or cloud) on other platforms."}
                        </p>
                    )}
                    {current.error_code && (
                        <p role="alert">
                            {current.error_code === "CACHE_NOT_PRIVATE"
                                ? "Engine storage must be accessible only to your account. Choose a private cache folder in the server startup settings."
                                : current.error_code === "CHECKSUM_MISMATCH"
                                  ? "The file does not match the reviewed model. It was not loaded. Choose the exact catalog version or download it here."
                                  : `${current.error_code}: preparation or engine startup failed. Check the file, available disk space and memory, then retry explicitly.`}
                        </p>
                    )}
                    {current.total_bytes > 0 && (
                        <div>
                            <progress
                                className="progress progress-primary w-full"
                                aria-label="Preparation progress"
                                value={current.completed_bytes}
                                max={current.total_bytes}
                            />
                            <p className="text-xs">
                                {Math.floor(current.completed_bytes / 1_000_000)} /{" "}
                                {Math.ceil(current.total_bytes / 1_000_000)} MB
                            </p>
                        </div>
                    )}
                    {model && (
                        <>
                            <p className="text-sm">
                                {model.name} · {(model.bytes / 1_000_000_000).toFixed(2)} GB · llama.cpp{" "}
                                {current.runtime_version}
                            </p>
                            <fieldset
                                className="space-y-3"
                                disabled={pending || busy || !current.supported || current.state === "ready"}
                            >
                                <label className="block text-sm">
                                    Model source
                                    <select
                                        aria-label="Local model source"
                                        className="select select-bordered w-full"
                                        value={source}
                                        onChange={(event) => setSource(event.target.value)}
                                    >
                                        <option value="existing">Use an existing file</option>
                                        <option value="download">Download the reviewed model</option>
                                    </select>
                                </label>
                                {source === "existing" ? (
                                    <label className="block text-sm">
                                        Existing GGUF file path
                                        <input
                                            aria-label="Existing GGUF file path"
                                            className="input input-bordered w-full"
                                            value={path}
                                            onChange={(event) => setPath(event.target.value)}
                                            maxLength={4096}
                                            placeholder={`/path/to/${model.filename}`}
                                        />
                                        <span className="text-xs opacity-70">
                                            Path on the computer running FFUUZZ, including an existing model folder. The
                                            file stays in place; only a matching SHA-256 is accepted.
                                        </span>
                                    </label>
                                ) : (
                                    <p className="text-sm">
                                        Downloads {model.filename} ({(model.bytes / 1_000_000_000).toFixed(2)} GB) and
                                        the reviewed engine (about 12 MB). Interrupted downloads can be continued by
                                        pressing this button again.
                                    </p>
                                )}
                                <button
                                    type="button"
                                    className="btn btn-outline"
                                    disabled={source === "existing" && !path.trim()}
                                    onClick={() =>
                                        prepare.mutate({
                                            model_id: model.id,
                                            download: source === "download",
                                            ...(source === "existing" ? { existing_path: path.trim() } : {}),
                                        })
                                    }
                                >
                                    {source === "existing"
                                        ? "Verify file and prepare engine"
                                        : "Download model and prepare engine"}
                                </button>
                            </fieldset>
                        </>
                    )}
                    {busy && (
                        <button
                            type="button"
                            className="btn btn-outline btn-sm"
                            disabled={pending}
                            onClick={() => cancel.mutate()}
                        >
                            Cancel preparation
                        </button>
                    )}
                    {current.state === "ready" && (
                        <button
                            type="button"
                            className="btn btn-outline btn-sm"
                            disabled={pending || current.active_requests > 0}
                            onClick={() => unload.mutate()}
                        >
                            Unload model from memory
                        </button>
                    )}
                </>
            )}
            <ActionError error={prepare.error || cancel.error || unload.error} action="Local model" />
        </section>
    );
}

export function EmbeddingModelSettings() {
    const [open, setOpen] = useState(false);
    return (
        <details
            id="embedding-model"
            className="ff-anchor-section space-y-3"
            onToggle={(event) => setOpen(event.currentTarget.open)}
        >
            <summary className="cursor-pointer font-medium">Qwen embeddings for HTTP detectors</summary>
            {open && <LocalModelSettings purpose="embeddings" />}
        </details>
    );
}
