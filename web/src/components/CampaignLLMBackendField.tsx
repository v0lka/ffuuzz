import { useQuery } from "@tanstack/react-query";
import { listLLMBackends } from "@/api/llmBackends";
import { ActionError } from "./ActionError";

interface Props {
    value?: string;
    onChange: (value: string) => void;
}

// A missing endpoint or stale profile never silently replaces a saved selection.
export function CampaignLLMBackendField({ value, onChange }: Props) {
    const profiles = useQuery({
        queryKey: ["llm", "backends"],
        queryFn: ({ signal }) => listLLMBackends(signal),
        staleTime: 60_000,
        retry: false,
        refetchOnWindowFocus: false,
    });
    const selectedId = value || "default";
    const selected = profiles.data?.find((profile) => profile.id === selectedId);
    const unsupported = selected && selected.provider !== "openai";
    const choices = profiles.data?.filter((profile) => profile.provider === "openai");
    return (
        <section aria-label="Campaign LLM provider profile" className="card bg-base-200 p-4 space-y-3 min-w-0 mt-4">
            <label className="text-sm font-semibold">
                LLM provider profile
                <select
                    aria-label="Campaign LLM provider profile"
                    className="select select-bordered w-full mt-2"
                    value={selectedId}
                    onChange={(event) => onChange(event.target.value === "default" ? "" : event.target.value)}
                >
                    <option value="default">Global local-model settings (default)</option>
                    {selectedId !== "default" && (!selected || unsupported) && (
                        <option value={selectedId} disabled>
                            Saved profile: {selectedId} (unavailable or unsupported)
                        </option>
                    )}
                    {choices
                        ?.filter((profile) => profile.id !== "default")
                        .map((profile) => (
                            <option key={profile.id} value={profile.id} disabled={!profile.enabled}>
                                {profile.id} — Local / {profile.model || "model not configured"}
                                {!profile.enabled ? " (disabled)" : ""}
                            </option>
                        ))}
                </select>
            </label>
            <p className="text-xs opacity-70">
                Used for this campaign's LLM assessments, reports and mutation preparation. Profiles may connect to
                local or cloud OpenAI-compatible servers. This list reads configuration and does not test a model
                connection.
            </p>
            {selected && !unsupported && (
                <p className="text-xs break-all">
                    Selected profile: {selected.id}. Provider: OpenAI-compatible server. Model:{" "}
                    {selected.model || "not configured"}.{" "}
                    {selected.enabled
                        ? "Enabled in server configuration."
                        : "Disabled in server configuration; LLM tasks cannot run."}
                </p>
            )}
            {unsupported && (
                <p role="alert" className="text-error text-sm">
                    The saved profile is not compatible with the configured model server. Choose a compatible profile
                    explicitly, or correct the global settings in Configuration. Your saved selection has not been
                    changed.
                </p>
            )}
            {profiles.isPending && (
                <p role="status" className="text-xs">
                    Loading server LLM profiles…
                </p>
            )}
            {profiles.error && (
                <>
                    <ActionError error={profiles.error} action="Could not load LLM profiles" />
                    <p className="text-xs opacity-70">
                        Profile metadata is unavailable on this server. Your existing selection is preserved; global
                        local-model settings remain the default.
                    </p>
                    <button
                        type="button"
                        className="btn btn-sm self-start"
                        disabled={profiles.isFetching}
                        onClick={() => {
                            void profiles.refetch();
                        }}
                    >
                        Reload LLM profiles
                    </button>
                </>
            )}
        </section>
    );
}
