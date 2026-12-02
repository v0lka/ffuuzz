import { useState } from "react";
import { Link } from "react-router-dom";
import { useMLCapabilities } from "@/hooks/mlCapabilities";
import type { CampaignMLConfig } from "@/types/ml";
import { disableCampaignML, campaignDetectorIssue, hasEnabledML } from "@/utils/mlPause";
import { ActionError } from "./ActionError";

export function CampaignMLFields({
    config,
    onChange,
}: {
    config?: CampaignMLConfig;
    onChange: (value: CampaignMLConfig) => void;
}) {
    const [open, setOpen] = useState(() => hasEnabledML(config));
    const selected = hasEnabledML(config);
    const capabilities = useMLCapabilities(open || selected);
    const current = capabilities.data;

    // An archived selection can always be repaired, including when status cannot be read.
    const detectorIssue = campaignDetectorIssue(config, current);
    return (
        <details
            className="border border-base-300 rounded-box p-4 space-y-3"
            open={open}
            onToggle={(event) => setOpen(event.currentTarget.open)}
        >
            <summary className="cursor-pointer font-medium">Additional anomaly detection</summary>
            {detectorIssue && config && (
                <div className="space-y-2">
                    <p role="alert" className="text-sm">
                        {detectorIssue}
                    </p>
                    <button type="button" className="btn btn-sm" onClick={() => onChange(disableCampaignML(config))}>
                        Disable ML for this campaign
                    </button>
                </div>
            )}
            <ActionError error={capabilities.error} action="Could not read detector availability" />
            {capabilities.isLoading && <p role="status">Checking detector availability…</p>}
            {current && !current.paused && (
                <div className="space-y-3">
                    <label className="flex items-center gap-2">
                        <input
                            className="checkbox checkbox-sm"
                            type="checkbox"
                            disabled={!current.isolation_forest.available}
                            checked={config?.isolation_forest?.enabled ?? false}
                            onChange={(event) =>
                                onChange({
                                    ...config,
                                    isolation_forest: {
                                        ...config?.isolation_forest,
                                        enabled: event.currentTarget.checked,
                                    },
                                })
                            }
                        />{" "}
                        Isolation Forest
                    </label>
                    <label className="flex items-center gap-2">
                        <input
                            className="checkbox checkbox-sm"
                            type="checkbox"
                            disabled={!current.embeddings.available && !config?.embeddings?.enabled}
                            checked={config?.embeddings?.enabled ?? false}
                            onChange={(event) =>
                                onChange({
                                    ...config,
                                    embeddings: { ...config?.embeddings, enabled: event.currentTarget.checked },
                                })
                            }
                        />{" "}
                        Compare response content with Qwen embeddings
                    </label>
                    {current.embeddings.enabled && !current.embeddings.available && (
                        <p className="text-sm">
                            <Link className="link" to="/config#embedding-model">
                                Prepare the local embedding model in Settings
                            </Link>{" "}
                            to enable content comparison.
                        </p>
                    )}
                    {!current.embeddings.enabled && (
                        <p className="text-sm">Managed embeddings require macOS with Apple Silicon.</p>
                    )}
                    <p className="text-xs opacity-70">
                        These detectors use additional control requests and produce informational findings.
                    </p>
                </div>
            )}
        </details>
    );
}
