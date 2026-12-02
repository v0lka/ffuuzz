import { useLayoutEffect, useRef, useState } from "react";
import { replaceEqualDeep } from "@tanstack/react-query";
import type { CampaignConfig, UpdateCampaignRequest } from "@/types/api";
import { validateCampaignConfig } from "@/api/campaigns";
import { assertCurrentAPIAccess, getAPIAccessRevision } from "@/api/access";
import {
    defaultCampaignConfig,
    recordingOrigin,
    sameRecordingSelection,
    withRegexPatterns,
} from "@/utils/campaignConfig";
import { MutationSettings } from "./MutationSettings";
import { ActionError } from "./ActionError";
import { CampaignMLFields } from "./CampaignMLFields";
import { campaignDetectorIssue, hasEnabledML } from "@/utils/mlPause";
import { useMLCapabilities } from "@/hooks/mlCapabilities";
import { llmMutationConfigError, withLLMMutationConfig } from "@/utils/llmMutations";
import { CampaignLLMBackendField } from "./CampaignLLMBackendField";
import { CampaignInputRetention, inputRetentionError } from "./CampaignInputRetention";
import {
    CampaignRecordingFields,
    CampaignTargetFields,
    CampaignDetectorFields,
    CampaignTriageFields,
    type RecordingFieldsProps,
} from "./CampaignFields";

export { defaultCampaignConfig } from "@/utils/campaignConfig";
export interface CampaignFormValues {
    name: string;
    recording_ids: string[];
    config: CampaignConfig;
}
type Props = RecordingFieldsProps & {
    initialName?: string;
    initialRecordingIDs?: string[];
    initialConfig?: CampaignConfig;
    submitLabel: string;
    isPending: boolean;
    submitError?: Error | null;
    onDirtyChange?: (dirty: boolean) => void;
    onSubmitStart?: () => void;
} & (
        | { onSubmit: (values: CampaignFormValues) => void; onSubmitUpdate?: never }
        | { onSubmit?: never; onSubmitUpdate: (values: UpdateCampaignRequest, acknowledgeSaved: () => void) => void }
    );

// Editing preserves extension fields that this UI does not expose.
export function CampaignConfigForm({
    initialName = "",
    initialRecordingIDs = [],
    initialConfig = defaultCampaignConfig,
    submitLabel,
    isPending,
    submitError,
    onSubmit,
    onSubmitUpdate,
    onDirtyChange,
    onSubmitStart,
    ...recordingProps
}: Props) {
    const [name, setName] = useState(initialName);
    const [recordingIDs, setRecordingIDs] = useState(initialRecordingIDs);
    const [config, setConfig] = useState<CampaignConfig>(() => ({
        ...initialConfig,
        target: {
            ...initialConfig.target,
            base_url:
                initialConfig.target.base_url ||
                recordingOrigin(
                    recordingProps.recordings.find((recording) => initialRecordingIDs.includes(recording.id)) ??
                        recordingProps.recordings[0],
                ),
        },
    }));
    const ml = useMLCapabilities(hasEnabledML(config.ml));
    const initialRegexText = (initialConfig.anomaly.regex_patterns ?? []).join("\n");
    const [regexText, setRegexText] = useState(initialRegexText);
    const [baseline, setBaseline] = useState({ name, recordingIDs, config, regexText });
    const [dictionaryError, setDictionaryError] = useState("");
    const [validationError, setValidationError] = useState<Error | null>(null);
    const [validating, setValidating] = useState(false);
    // Leaving this form cancels its draft validation before a save can start.
    const validation = useRef<AbortController | null>(null);
    useLayoutEffect(() => () => validation.current?.abort(), []);
    const dirty =
        name !== baseline.name ||
        !sameRecordingSelection(baseline.recordingIDs, recordingIDs) ||
        replaceEqualDeep(baseline.config, config) !== baseline.config ||
        regexText !== baseline.regexText ||
        !!dictionaryError;
    useLayoutEffect(() => {
        onDirtyChange?.(dirty);
    }, [dirty, onDirtyChange]);
    useLayoutEffect(() => () => onDirtyChange?.(false), [onDirtyChange]);

    const submit = async (event: React.FormEvent<HTMLFormElement>) => {
        event.preventDefault();
        if (
            validation.current ||
            isPending ||
            dictionaryError ||
            !name.trim() ||
            (!onSubmitUpdate && !recordingIDs.length)
        )
            return;
        onSubmitStart?.();
        setValidationError(null);
        // Keep the saved regex bytes when the editor did not touch the text.
        const value = withLLMMutationConfig(
            onSubmitUpdate && regexText === baseline.regexText ? config : withRegexPatterns(config, regexText),
        );
        const acknowledgeSaved = () => {
            setConfig(value);
            setBaseline({ name, recordingIDs, config: value, regexText });
        };
        const values = { name: name.trim(), recording_ids: recordingIDs, config: value };
        const update: UpdateCampaignRequest = {};
        if (onSubmitUpdate) {
            // Compare the same normalized form values, including the initial target fallback.
            const baselineValue = withLLMMutationConfig(baseline.config);
            if (values.name !== baseline.name.trim()) update.name = values.name;
            if (!sameRecordingSelection(baseline.recordingIDs, recordingIDs)) update.recording_ids = recordingIDs;
            if (replaceEqualDeep(baselineValue, value) !== baselineValue) update.config = value;
            if (!update.config) {
                onSubmitUpdate(update, acknowledgeSaved);
                return;
            }
            if (!event.currentTarget.reportValidity()) return;
        }
        const llmError = llmMutationConfigError(config.mutations.llm);
        if (llmError) {
            setValidationError(new Error(llmError));
            return;
        }
        const retentionError = inputRetentionError(config.reproducibility);
        if (retentionError) {
            setValidationError(new Error(retentionError));
            return;
        }
        const detectorIssue = campaignDetectorIssue(config.ml, ml.data);
        if (detectorIssue) {
            setValidationError(new Error(detectorIssue));
            return;
        }
        if (config.limits.max_tests <= 0 && config.limits.duration_sec <= 0) {
            setValidationError(new Error("Set a positive test limit or duration."));
            return;
        }
        const pending = new AbortController();
        validation.current = pending;
        setValidating(true);
        const startedAt = getAPIAccessRevision();
        try {
            await validateCampaignConfig(value, pending.signal);
            if (pending.signal.aborted) return;
            // A save must use the access context that validated its draft.
            assertCurrentAPIAccess(startedAt);
            if (onSubmitUpdate) onSubmitUpdate(update, acknowledgeSaved);
            else onSubmit(values);
        } catch (cause) {
            if (!pending.signal.aborted)
                setValidationError(cause instanceof Error ? cause : new Error("Could not validate campaign settings."));
        } finally {
            validation.current = null;
            if (!pending.signal.aborted) setValidating(false);
        }
    };

    return (
        <form
            noValidate={!!onSubmitUpdate}
            onSubmit={(event) => {
                void submit(event);
            }}
            className="ff-campaign-form min-w-0 space-y-6"
        >
            <fieldset disabled={isPending || validating} className="min-w-0 space-y-6">
                <ActionError error={validationError} action="Validation failed" />
                <ActionError error={submitError} action="Could not save campaign" />
                <section
                    id="campaign-edit-recordings"
                    aria-label="Edit campaign recordings"
                    className="ff-anchor-section"
                >
                    <CampaignRecordingFields
                        {...recordingProps}
                        name={name}
                        onNameChange={setName}
                        recordingIDs={recordingIDs}
                        onToggle={(id) =>
                            setRecordingIDs((previous) =>
                                previous.includes(id) ? previous.filter((value) => value !== id) : [...previous, id],
                            )
                        }
                    />
                </section>
                <section
                    id="campaign-edit-target"
                    aria-label="Edit campaign target and limits"
                    className="ff-anchor-section space-y-4"
                >
                    <CampaignTargetFields
                        config={config}
                        onChange={setConfig}
                        onTargetChange={(base_url) =>
                            setConfig((previous) => ({ ...previous, target: { ...previous.target, base_url } }))
                        }
                    />
                    <CampaignLLMBackendField
                        value={config.llm_backend}
                        onChange={(llm_backend) => setConfig((previous) => ({ ...previous, llm_backend }))}
                    />
                    <CampaignInputRetention
                        value={config.reproducibility}
                        onChange={(reproducibility) => setConfig((previous) => ({ ...previous, reproducibility }))}
                    />
                </section>
                <section
                    id="campaign-edit-mutations"
                    aria-label="Edit campaign mutations"
                    className="ff-anchor-section"
                >
                    <MutationSettings
                        config={config.mutations}
                        onChange={(mutations) => setConfig((previous) => ({ ...previous, mutations }))}
                        onError={setDictionaryError}
                    />
                </section>
                <section
                    id="campaign-edit-detectors"
                    aria-label="Edit campaign detectors"
                    className="ff-anchor-section space-y-4"
                >
                    <CampaignDetectorFields
                        config={config.anomaly}
                        onChange={(anomaly) => setConfig((previous) => ({ ...previous, anomaly }))}
                        regexText={regexText}
                        onRegexChange={setRegexText}
                    />
                    <CampaignMLFields
                        config={config.ml}
                        onChange={(ml) => setConfig((previous) => ({ ...previous, ml }))}
                    />
                </section>
                <section id="campaign-edit-triage" aria-label="Edit campaign triage" className="ff-anchor-section">
                    <CampaignTriageFields
                        config={config.triage}
                        onChange={(triage) => setConfig((previous) => ({ ...previous, triage }))}
                    />
                </section>
                <div className="ff-form-actions">
                    <button
                        type="submit"
                        className="btn btn-primary w-full sm:w-auto"
                        disabled={
                            !name.trim() ||
                            (!onSubmitUpdate && !recordingIDs.length) ||
                            isPending ||
                            validating ||
                            !!dictionaryError
                        }
                    >
                        {isPending || validating ? (
                            <span className="loading loading-spinner loading-sm" />
                        ) : (
                            submitLabel
                        )}
                    </button>
                    <p className="text-xs opacity-70">Review your changes, then save the campaign.</p>
                </div>
            </fieldset>
        </form>
    );
}
