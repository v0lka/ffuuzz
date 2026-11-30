import { useEffect, useState } from "react";
import { Link } from "react-router-dom";
import { useRecordingChoices } from "@/hooks/queries";
import type { AutopilotConfigureRequest, AutopilotScope, AutopilotSnapshot } from "@/types/autopilot";
import { RecordingPicker } from "./RecordingPicker";

const lines = (text: string, splitOnComma: boolean) =>
    text
        .split(splitOnComma ? /[\n,]/ : /\n/)
        .map((value) => value.trim())
        .filter(Boolean);
function StringListField({
    label,
    values,
    onChange,
    required = false,
    splitOnComma = true,
}: {
    label: string;
    values: string[];
    onChange: (values: string[]) => void;
    required?: boolean;
    splitOnComma?: boolean;
}) {
    const [draft, setDraft] = useState(values.join("\n"));
    useEffect(() => {
        if (JSON.stringify(lines(draft, splitOnComma)) !== JSON.stringify(values)) setDraft(values.join("\n"));
    }, [values, draft, splitOnComma]);
    return (
        <textarea
            aria-label={label}
            required={required}
            className="textarea textarea-bordered w-full mt-1"
            value={draft}
            onChange={(event) => {
                setDraft(event.target.value);
                onChange(lines(event.target.value, splitOnComma));
            }}
        />
    );
}
const emptyTarget = () => ({
    origin: "",
    allow_paths: ["/"],
    exclude_paths: [] as string[],
    methods: ["GET", "POST", "PUT", "PATCH", "DELETE", "HEAD", "OPTIONS"],
});
export function AutopilotScopeForm({
    snapshot,
    locked,
    onSubmit,
}: {
    snapshot: AutopilotSnapshot;
    locked: boolean;
    onSubmit: (body: AutopilotConfigureRequest) => void;
}) {
    const choices = useRecordingChoices();
    const recordings = choices.data?.pages.flat() ?? [];
    // Input refs are immutable snapshots, not the source recording UUIDs. An
    // edit explicitly reselects recordings and never guesses the old selection.
    const [recordingIDs, setRecordingIDs] = useState<string[]>([]);
    const [scope, setScope] = useState<AutopilotScope>(() =>
        snapshot.scope
            ? structuredClone(snapshot.scope)
            : {
                  targets: [emptyTarget()],
                  credentials: [],
                  redirects: "none",
                  allow_fuzzing: false,
                  allow_reproduction: false,
              },
    );
    // A draft and its comparison revision must describe the same saved state.
    const [revision, setRevision] = useState(snapshot.task.revision);
    const stale = revision !== snapshot.task.revision;
    const reload = () => {
        setScope(
            snapshot.scope
                ? structuredClone(snapshot.scope)
                : {
                      targets: [emptyTarget()],
                      credentials: [],
                      redirects: "none",
                      allow_fuzzing: false,
                      allow_reproduction: false,
                  },
        );
        setRecordingIDs([]);
        setRevision(snapshot.task.revision);
    };
    const targetChange = (index: number, patch: Partial<AutopilotScope["targets"][number]>) =>
        setScope((previous) => ({
            ...previous,
            targets: previous.targets.map((target, position) =>
                position === index ? { ...target, ...patch } : target,
            ),
        }));
    return (
        <form
            aria-label="Task scope and inputs"
            className="space-y-4"
            onSubmit={(event) => {
                event.preventDefault();
                if (!locked && !stale && recordingIDs.length)
                    onSubmit({ expected_revision: revision, recording_ids: recordingIDs, scope });
            }}
        >
            {stale && (
                <div role="alert" className="alert alert-warning">
                    <span>The saved settings have changed. Reload them before saving this form.</span>
                    <button type="button" className="btn btn-sm" disabled={locked} onClick={reload}>
                        Reload saved settings
                    </button>
                </div>
            )}
            <fieldset disabled={locked} className="space-y-4">
                <p className="text-sm opacity-70">
                    Choose the saved recordings and the exact HTTP boundaries for this task. Saving captures immutable
                    inputs and requires a new plan before Start.
                </p>
                <p className="text-xs">
                    Saved input snapshots: {snapshot.task.input_refs.length}. Selected recordings for this edit:{" "}
                    {recordingIDs.length}.
                </p>
                <RecordingPicker
                    recordings={recordings}
                    selectedIDs={recordingIDs}
                    onToggle={(id) =>
                        setRecordingIDs((previous) =>
                            previous.includes(id) ? previous.filter((value) => value !== id) : [...previous, id],
                        )
                    }
                    label="Autopilot recording choices"
                    height={200}
                    hasMore={choices.hasNextPage}
                    checkboxLabel={(recording) => `Use recording ${recording.id}`}
                />
                {!recordings.length && !choices.isPending && (
                    <p className="text-sm">
                        No recordings loaded.{" "}
                        <Link className="link" to="/recordings">
                            View recordings
                        </Link>
                    </p>
                )}
                {choices.error && (
                    <p role="alert">
                        Could not load recording metadata.{" "}
                        <button
                            className="link"
                            type="button"
                            onClick={() => {
                                void choices.refetch();
                            }}
                        >
                            Retry recordings
                        </button>
                    </p>
                )}
                {choices.hasNextPage && (
                    <button
                        className="btn btn-sm"
                        type="button"
                        disabled={choices.isFetchingNextPage}
                        onClick={() => {
                            void choices.fetchNextPage();
                        }}
                    >
                        Load more recordings
                    </button>
                )}
                {scope.targets.map((target, index) => (
                    <section
                        key={index}
                        aria-label={`HTTP target ${index + 1}`}
                        className="rounded-box border border-base-300 p-3 space-y-3"
                    >
                        <label className="block text-sm">
                            Exact origin
                            <input
                                aria-label={`Target ${index + 1} origin`}
                                type="url"
                                className="input input-bordered input-sm w-full mt-1"
                                placeholder="https://example.test"
                                required
                                value={target.origin}
                                onChange={(event) => targetChange(index, { origin: event.target.value })}
                            />
                        </label>
                        <div className="grid sm:grid-cols-3 gap-3">
                            <label className="text-xs">
                                Allowed path prefixes
                                <StringListField
                                    label={`Target ${index + 1} allowed paths`}
                                    required
                                    splitOnComma={false}
                                    values={target.allow_paths}
                                    onChange={(allow_paths) => targetChange(index, { allow_paths })}
                                />
                            </label>
                            <label className="text-xs">
                                Excluded path prefixes
                                <StringListField
                                    label={`Target ${index + 1} excluded paths`}
                                    splitOnComma={false}
                                    values={target.exclude_paths}
                                    onChange={(exclude_paths) => targetChange(index, { exclude_paths })}
                                />
                            </label>
                            <label className="text-xs">
                                Allowed HTTP methods
                                <StringListField
                                    label={`Target ${index + 1} methods`}
                                    required
                                    values={target.methods}
                                    onChange={(methods) =>
                                        targetChange(index, { methods: methods.map((method) => method.toUpperCase()) })
                                    }
                                />
                            </label>
                        </div>
                        <p className="text-xs opacity-70">One path prefix per line; commas are part of a path.</p>
                        {scope.targets.length > 1 && (
                            <button
                                className="btn btn-ghost btn-xs"
                                type="button"
                                onClick={() =>
                                    setScope((previous) => ({
                                        ...previous,
                                        targets: previous.targets.filter((_, position) => position !== index),
                                    }))
                                }
                            >
                                Remove target {index + 1}
                            </button>
                        )}
                    </section>
                ))}
                <button
                    className="btn btn-outline btn-sm"
                    type="button"
                    disabled={scope.targets.length >= 16}
                    onClick={() =>
                        setScope((previous) => ({ ...previous, targets: [...previous.targets, emptyTarget()] }))
                    }
                >
                    Add HTTP target
                </button>
                <div className="flex flex-wrap gap-4">
                    <label className="flex items-center gap-2 text-sm">
                        <input
                            type="checkbox"
                            className="checkbox checkbox-sm"
                            checked={scope.allow_fuzzing}
                            onChange={(event) =>
                                setScope((previous) => ({ ...previous, allow_fuzzing: event.target.checked }))
                            }
                        />
                        Allow Fuzzer HTTP checks
                    </label>
                    <label className="flex items-center gap-2 text-sm">
                        <input
                            type="checkbox"
                            className="checkbox checkbox-sm"
                            checked={scope.allow_reproduction}
                            onChange={(event) =>
                                setScope((previous) => ({ ...previous, allow_reproduction: event.target.checked }))
                            }
                        />
                        Allow Triage reproduction
                    </label>
                </div>
                <label className="block text-sm">
                    Redirect policy
                    <select
                        aria-label="Redirect policy"
                        className="select select-bordered select-sm ml-3"
                        value={scope.redirects}
                        onChange={(event) => setScope((previous) => ({ ...previous, redirects: event.target.value }))}
                    >
                        <option value="none">Do not follow redirects</option>
                        <option value="same_origin">Follow within the same allowed origin</option>
                    </select>
                </label>
                <details>
                    <summary className="cursor-pointer text-sm">
                        Credential references ({scope.credentials.length})
                    </summary>
                    <p className="text-xs opacity-70 my-2">
                        Use server-owned references and allowed destinations. Never paste credential values here.
                    </p>
                    {scope.credentials.map((credential, index) => (
                        <fieldset
                            key={index}
                            aria-label={`Credential reference ${index + 1}`}
                            className="grid sm:grid-cols-3 gap-3 border border-base-300 rounded-box p-3 mt-2"
                        >
                            {(["ref", "destinations", "headers"] as const).map((field) => (
                                <label key={field} className="text-xs capitalize">
                                    {field}
                                    {field === "ref" ? (
                                        <input
                                            className="input input-sm input-bordered w-full mt-1"
                                            aria-label={`Credential ${index + 1} ${field}`}
                                            required
                                            value={credential.ref}
                                            onChange={(event) =>
                                                setScope((previous) => ({
                                                    ...previous,
                                                    credentials: previous.credentials.map((item, position) =>
                                                        position === index
                                                            ? { ...item, ref: event.target.value }
                                                            : item,
                                                    ),
                                                }))
                                            }
                                        />
                                    ) : (
                                        <StringListField
                                            label={`Credential ${index + 1} ${field}`}
                                            values={credential[field]}
                                            required
                                            onChange={(values) =>
                                                setScope((previous) => ({
                                                    ...previous,
                                                    credentials: previous.credentials.map((item, position) =>
                                                        position === index ? { ...item, [field]: values } : item,
                                                    ),
                                                }))
                                            }
                                        />
                                    )}
                                </label>
                            ))}
                            <button
                                type="button"
                                className="btn btn-ghost btn-xs"
                                onClick={() =>
                                    setScope((previous) => ({
                                        ...previous,
                                        credentials: previous.credentials.filter((_, position) => position !== index),
                                    }))
                                }
                            >
                                Remove credential reference {index + 1}
                            </button>
                        </fieldset>
                    ))}
                    <button
                        type="button"
                        className="btn btn-outline btn-sm mt-2"
                        disabled={scope.credentials.length >= 16}
                        onClick={() =>
                            setScope((previous) => ({
                                ...previous,
                                credentials: [...previous.credentials, { ref: "", destinations: [], headers: [] }],
                            }))
                        }
                    >
                        Add credential reference
                    </button>
                </details>
                <button type="submit" className="btn btn-primary btn-sm" disabled={stale || !recordingIDs.length}>
                    Save inputs and scope
                </button>
            </fieldset>
        </form>
    );
}
