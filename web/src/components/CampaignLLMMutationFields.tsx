import type { LLMMutationConfig } from "@/types/api";
import { llmMutationConfigError, llmMutationLimits } from "@/utils/llmMutations";

interface Props {
    config?: LLMMutationConfig;
    onChange: (config: LLMMutationConfig) => void;
}

// This edits preparation settings only; provider calls belong to an explicit campaign start.
export function CampaignLLMMutationFields({ config, onChange }: Props) {
    const enabled = config?.enabled === true;
    const error = llmMutationConfigError(config);
    return (
        <section aria-label="LLM mutation settings" className="border border-base-300 rounded-box p-3 space-y-3">
            <label className="flex items-center gap-3 text-sm font-medium">
                <input
                    type="checkbox"
                    aria-label="Enable LLM mutations"
                    className="toggle toggle-sm"
                    checked={enabled}
                    onChange={(event) => {
                        // Disabled campaigns cannot retain active preparation budgets.
                        onChange(event.target.checked ? { ...config, enabled: true } : { enabled: false });
                    }}
                />
                LLM mutations
            </label>
            <p className="text-xs opacity-70">
                Supports recorded JSON string fields. Original values, field names and credentials are not sent to the
                model. Payloads are prepared once during Starting, before any target traffic, then reused within the
                campaign's normal request limits. An unavailable provider, missing supported fields or a rejected plan
                stops startup.
            </p>
            <p className="text-xs opacity-70">
                Uses a provider configured on the server. Saving or validating this campaign does not contact the model.
            </p>
            <fieldset disabled={!enabled} className="grid sm:grid-cols-3 gap-3">
                {llmMutationLimits.map((limit) => {
                    const value = config?.[limit.key] ?? 0;
                    return (
                        <label key={limit.key} className="text-xs min-w-0">
                            {limit.label}
                            <input
                                aria-label={`LLM mutation ${limit.label.toLowerCase()}`}
                                type="number"
                                min={0}
                                max={limit.max}
                                step={1}
                                value={value}
                                aria-invalid={!Number.isInteger(value) || value < 0 || value > limit.max}
                                className="input input-bordered input-sm w-full mt-1"
                                onChange={(event) =>
                                    onChange({ ...config, enabled, [limit.key]: Number(event.target.value) })
                                }
                            />
                            <span className="block opacity-70 mt-1">
                                1–{limit.max}; 0 = {limit.defaultValue}
                            </span>
                        </label>
                    );
                })}
            </fieldset>
            {error && (
                <p role="alert" className="text-xs text-error">
                    {error}
                </p>
            )}
        </section>
    );
}
