import type { CampaignConfig } from "@/types/api";

type Reproducibility = NonNullable<CampaignConfig["reproducibility"]>;

// Retention is an explicit opt-in; disabling it never claims to delete existing snapshots.
export function inputRetentionError(value?: Reproducibility): string | null {
    const hours = value?.retention_hours;
    return value?.retain_inputs &&
        hours !== undefined &&
        hours !== 0 &&
        (!Number.isInteger(hours) || hours < 1 || hours > 168)
        ? "Keep saved run inputs for 1–168 whole hours."
        : null;
}

export function CampaignInputRetention({
    value,
    onChange,
}: {
    value?: Reproducibility;
    onChange: (value: Reproducibility) => void;
}) {
    return (
        <section aria-label="Saved run inputs" className="card bg-base-200">
            <div className="card-body p-4 space-y-3">
                <h2 className="font-semibold">Saved run inputs</h2>
                <label className="flex items-center gap-2 text-sm">
                    <input
                        type="checkbox"
                        className="checkbox checkbox-sm"
                        checked={value?.retain_inputs ?? false}
                        onChange={(event) =>
                            onChange({
                                ...value,
                                retain_inputs: event.target.checked,
                                retention_hours: event.target.checked ? value?.retention_hours || 24 : undefined,
                            })
                        }
                    />
                    Keep inputs to repeat this run later
                </label>
                <p className="text-xs opacity-70">
                    Saved inputs can contain cookies, tokens and other credentials. They expire automatically; you can
                    also delete a snapshot from run history while keeping its history entry.
                </p>
                {value?.retain_inputs && (
                    <label className="text-sm">
                        Keep inputs for (hours)
                        <input
                            aria-label="Keep inputs for (hours)"
                            className="input input-bordered input-sm w-32 block mt-1"
                            type="number"
                            required
                            min={1}
                            max={168}
                            step={1}
                            value={value.retention_hours || 24}
                            onChange={(event) => onChange({ ...value, retention_hours: Number(event.target.value) })}
                        />
                    </label>
                )}
                <p className="text-xs opacity-70">
                    Default retention is 24 hours. Turning this off affects future runs; delete existing snapshots
                    separately in run history.
                </p>
            </div>
        </section>
    );
}
