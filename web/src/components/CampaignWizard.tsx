import { assertCurrentAPIAccess, getAPIAccessRevision } from "@/api/access";
import { validateCampaignConfig } from "@/api/campaigns";
import { ApiClientError } from "@/api/client";
import { useMLCapabilities } from "@/hooks/mlCapabilities";
import { useMutationCatalog } from "@/hooks/queries";
import type { CampaignConfig } from "@/types/api";
import { defaultCampaignConfig, recordingOrigin, withRegexPatterns } from "@/utils/campaignConfig";
import { llmMutationConfigError, withLLMMutationConfig } from "@/utils/llmMutations";
import { campaignDetectorIssue, hasEnabledML } from "@/utils/mlPause";
import { useEffect, useLayoutEffect, useRef, useState } from "react";
import { Link } from "react-router-dom";
import { ActionError } from "./ActionError";
import type { CampaignFormValues } from "./CampaignConfigForm";
import {
    CampaignDetectorFields,
    CampaignRecordingFields,
    CampaignTargetFields,
    CampaignTriageFields,
    type RecordingFieldsProps,
} from "./CampaignFields";
import { CampaignInputRetention, inputRetentionError } from "./CampaignInputRetention";
import { CampaignLLMBackendField } from "./CampaignLLMBackendField";
import { CampaignMLFields } from "./CampaignMLFields";
import { MutationSettings } from "./MutationSettings";
import { RecordingKindRequiredNotice } from "./RecordingPurpose";
import { UnsavedChangesWarning } from "./UnsavedChangesWarning";
import { CampaignReview, steps } from "./CampaignWizardReview";

const stepDescriptions = [
    "Name the campaign and choose the saved requests it will use as seeds.",
    "Confirm the destination, resource limits and optional input retention.",
    "Choose how requests can change and review any optional payload settings.",
    "Select the response changes and patterns that should produce findings.",
    "Set how findings are confirmed and whether their inputs are minimized.",
    "Review the server-validated configuration, then create or create and start the campaign.",
];
interface Props extends RecordingFieldsProps {
    isPending: boolean;
    submitError?: Error | null;
    createdCampaignId?: string;
    creationLocked?: boolean;
    initialConfig?: CampaignConfig;
    initialRecordingID?: string;
    canDiscardDraft?: () => boolean;
    onFinish: (values: CampaignFormValues, start: boolean) => Promise<void>;
}

export function CampaignWizard({
    initialConfig = defaultCampaignConfig,
    initialRecordingID,
    isPending,
    submitError,
    createdCampaignId,
    creationLocked = false,
    canDiscardDraft,
    onFinish,
    ...recordingProps
}: Props) {
    const [step, setStep] = useState(0);
    const [furthestStep, setFurthestStep] = useState(0);
    const [name, setName] = useState("");
    const [recordingIDs, setRecordingIDs] = useState<string[]>(() => (initialRecordingID ? [initialRecordingID] : []));
    const [config, setConfig] = useState<CampaignConfig>(() => structuredClone(initialConfig));
    const ml = useMLCapabilities(hasEnabledML(config.ml));
    const [regexText, setRegexText] = useState((initialConfig.anomaly.regex_patterns ?? []).join("\n"));
    const [dictionaryError, setDictionaryError] = useState("");
    const [error, setError] = useState<Error | null>(null);
    const [review, setReview] = useState<CampaignFormValues | null>(null);
    const [validating, setValidating] = useState(false);
    const targetTouched = useRef(!!initialConfig.target.base_url);
    const inFlight = useRef(false);
    const validation = useRef<AbortController | null>(null);
    const reviewRevision = useRef<number | null>(null);
    useLayoutEffect(() => () => validation.current?.abort(), []);
    const form = useRef<HTMLFormElement>(null);
    const title = useRef<HTMLHeadingElement>(null);
    const catalog = useMutationCatalog();
    const locked = isPending || validating || creationLocked || !!createdCampaignId;
    const selectedSeed = recordingProps.recordings.find((recording) => recordingIDs.includes(recording.id));
    const origin = recordingOrigin(selectedSeed);
    const unclassified = recordingProps.recordings.filter(
        (recording) => recordingIDs.includes(recording.id) && recording.kind === "unclassified",
    );
    const initialDraft = useRef({
        config: JSON.stringify(initialConfig),
        recordingIDs: initialRecordingID ? [initialRecordingID] : [],
        regexText: (initialConfig.anomaly.regex_patterns ?? []).join("\n"),
    });
    // An automatic origin suggestion alone does not create an edited draft.
    const comparableConfig = targetTouched.current
        ? config
        : { ...config, target: { ...config.target, base_url: initialConfig.target.base_url } };
    const dirty =
        name !== "" ||
        JSON.stringify(recordingIDs) !== JSON.stringify(initialDraft.current.recordingIDs) ||
        JSON.stringify(comparableConfig) !== initialDraft.current.config ||
        regexText !== initialDraft.current.regexText ||
        !!dictionaryError;

    // Suggestions follow selected seeds until the user takes ownership of the target.
    useEffect(() => {
        if (!targetTouched.current)
            setConfig((previous) => ({ ...previous, target: { ...previous.target, base_url: origin } }));
    }, [origin]);
    useEffect(() => {
        title.current?.focus();
    }, [step]);

    const localError = (atStep = step): string | null => {
        if (atStep === 0) {
            if (!name.trim()) return "Enter a campaign name.";
            if (new TextEncoder().encode(name.trim()).length > 255)
                return "Campaign name must fit within 255 UTF-8 bytes.";
            if (!recordingIDs.length) return "Select at least one recording.";
            if (recordingIDs.length > 1000) return "Select at most 1,000 recordings.";
        }
        if (atStep === 1) {
            const retentionError = inputRetentionError(config.reproducibility);
            if (retentionError) return retentionError;
            try {
                const target = config.target.base_url ?? "";
                const url = new URL(target);
                // Raw delimiters include empty queries/fragments; escaped path bytes stay intact.
                if (
                    !["http:", "https:"].includes(url.protocol) ||
                    !url.hostname ||
                    url.username ||
                    url.password ||
                    target.includes("?") ||
                    target.includes("#") ||
                    new TextEncoder().encode(target).length > 8192
                )
                    return "Use an HTTP or HTTPS target without credentials, a query or a fragment, within 8,192 bytes.";
            } catch {
                return "Enter a valid HTTP or HTTPS target base URL.";
            }
            if (config.limits.max_tests <= 0 && config.limits.duration_sec <= 0)
                return "Set a positive test limit or duration.";
        }
        if (atStep === 2) {
            if (dictionaryError) return dictionaryError;
            const llmError = llmMutationConfigError(config.mutations.llm);
            if (llmError) return llmError;
            if (catalog.isLoading) return "Wait for the mutation catalog to load.";
            if (catalog.error || !catalog.data) return "Load the server mutation catalog before continuing.";
        }
        if (atStep === 3 && config.anomaly.latency_multiplier > 0 && config.anomaly.latency_multiplier <= 1)
            return "Latency multiplier must be 0 (disabled) or greater than 1.";
        if (atStep === 3) return campaignDetectorIssue(config.ml, ml.data);
        return null;
    };

    const validateCurrentStep = () => {
        const message = localError();
        if (message) {
            setError(new Error(message));
            return false;
        }
        if (!form.current?.checkValidity()) {
            form.current?.reportValidity();
            setError(new Error("Check the required fields and allowed ranges on this step."));
            return false;
        }
        return true;
    };

    // Every route into Review validates the entire draft again, including skipped visited steps.
    const prepareReview = async () => {
        if (locked || inFlight.current) return;
        setError(null);
        for (let index = 0; index < 5; index++) {
            const message = localError(index);
            if (message) {
                setStep(index);
                setError(new Error(message));
                return;
            }
        }
        if (!validateCurrentStep()) return;
        inFlight.current = true;
        setValidating(true);
        const pending = new AbortController();
        validation.current = pending;
        const startedAt = getAPIAccessRevision();
        try {
            const normalized = await validateCampaignConfig(
                withLLMMutationConfig(withRegexPatterns(config, regexText)),
                pending.signal,
            );
            if (pending.signal.aborted) return;
            assertCurrentAPIAccess(startedAt);
            if (
                !normalized.target ||
                !normalized.limits ||
                !normalized.mutations ||
                !normalized.anomaly ||
                !normalized.triage
            )
                throw new Error("The server returned an incomplete validated configuration. Try validation again.");
            setConfig(normalized);
            setRegexText((normalized.anomaly.regex_patterns ?? []).join("\n"));
            setReview({ name: name.trim(), recording_ids: [...recordingIDs], config: normalized });
            reviewRevision.current = startedAt;
            setStep(5);
            setFurthestStep(5);
        } catch (cause) {
            if (!pending.signal.aborted)
                setError(cause instanceof Error ? cause : new Error("Could not validate campaign settings."));
        } finally {
            validation.current = null;
            inFlight.current = false;
            if (!pending.signal.aborted) setValidating(false);
        }
    };

    const visitStep = (index: number) => {
        if (locked || inFlight.current || index === step || index > furthestStep) return;
        setError(null);
        if (index > step && !validateCurrentStep()) return;
        setReview(null);
        reviewRevision.current = null;
        if (index === 5) void prepareReview();
        else setStep(index);
    };

    // Enter never creates a campaign. Ordinary forward transitions keep native validation.
    const next = async () => {
        if (locked || inFlight.current) return;
        if (step === 4) {
            await prepareReview();
            return;
        }
        setError(null);
        if (!validateCurrentStep()) return;
        setStep(step + 1);
        setFurthestStep((previous) => Math.max(previous, step + 1));
    };

    const finish = async (start: boolean) => {
        if (!review || isPending || inFlight.current) return;
        if (start && unclassified.length) {
            setError(new Error("Choose a replay purpose for the selected unclassified recordings before starting."));
            return;
        }
        inFlight.current = true;
        try {
            assertCurrentAPIAccess(reviewRevision.current ?? -1);
            await onFinish(review, start);
        } catch (cause) {
            setError(cause instanceof Error ? cause : new Error("Could not create campaign."));
            if (reviewRevision.current !== getAPIAccessRevision()) {
                setReview(null);
                setStep(4);
            }
        } finally {
            inFlight.current = false;
        }
    };

    return (
        <form
            ref={form}
            className="ff-campaign-form ff-campaign-wizard"
            onSubmit={(event) => event.preventDefault()}
            onKeyDown={(event) => {
                if (event.key === "Enter" && step < 5 && event.target instanceof HTMLInputElement)
                    event.preventDefault();
            }}
        >
            <UnsavedChangesWarning
                when={() =>
                    dirty && (canDiscardDraft ? canDiscardDraft() : !isPending && !creationLocked && !createdCampaignId)
                }
            />
            <nav aria-label="Campaign creation steps" className="ff-wizard-nav">
                <p className="ff-page-eyebrow">CAMPAIGN SETUP</p>
                <ol className="ff-wizard-steps">
                    {steps.map((label, index) => (
                        <li key={label} aria-current={step === index ? "step" : undefined}>
                            <button
                                type="button"
                                className="flex items-center gap-2 text-left disabled:cursor-default disabled:opacity-50"
                                aria-label={`Go to ${label} step`}
                                disabled={locked || index === step || index > furthestStep}
                                onClick={() => visitStep(index)}
                            >
                                <span className="ff-wizard-number">{index + 1}</span>
                                <span>{label}</span>
                            </button>
                        </li>
                    ))}
                </ol>
            </nav>
            <div className="min-w-0 space-y-5">
                <header>
                    <h2 ref={title} tabIndex={-1} className="font-semibold text-lg outline-none">
                        Step {step + 1} of 6: {steps[step]}
                    </h2>
                    <p className="text-sm opacity-70 mt-1">{stepDescriptions[step]}</p>
                </header>
                <ActionError error={error} action="Check campaign settings" />
                <ActionError
                    error={submitError}
                    action={createdCampaignId ? "Could not start created campaign" : "Could not create campaign"}
                />
                {submitError instanceof ApiClientError && submitError.code === "RECORDING_KIND_REQUIRED" && (
                    <RecordingKindRequiredNotice campaignId={createdCampaignId} error={submitError} />
                )}

                {/* Hidden steps stay mounted so drafts and native control state survive navigation. */}
                <fieldset hidden={step !== 0} disabled={locked || step !== 0} className="min-w-0">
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
                </fieldset>
                <fieldset hidden={step !== 1} disabled={locked || step !== 1} className="min-w-0">
                    <CampaignTargetFields
                        config={config}
                        onChange={setConfig}
                        onTargetChange={(base_url) => {
                            targetTouched.current = true;
                            setConfig((previous) => ({ ...previous, target: { ...previous.target, base_url } }));
                        }}
                    />
                    <CampaignLLMBackendField
                        value={config.llm_backend}
                        onChange={(llm_backend) => setConfig((previous) => ({ ...previous, llm_backend }))}
                    />
                    <CampaignInputRetention
                        value={config.reproducibility}
                        onChange={(reproducibility) => setConfig((previous) => ({ ...previous, reproducibility }))}
                    />
                </fieldset>
                <fieldset hidden={step !== 2} disabled={locked || step !== 2} className="min-w-0">
                    <MutationSettings
                        config={config.mutations}
                        onChange={(mutations) => setConfig((previous) => ({ ...previous, mutations }))}
                        onError={setDictionaryError}
                    />
                </fieldset>
                <fieldset hidden={step !== 3} disabled={locked || step !== 3} className="min-w-0">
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
                </fieldset>
                <fieldset hidden={step !== 4} disabled={locked || step !== 4} className="min-w-0">
                    <CampaignTriageFields
                        config={config.triage}
                        onChange={(triage) => setConfig((previous) => ({ ...previous, triage }))}
                    />
                </fieldset>

                {step === 5 && review && (
                    <CampaignReview
                        review={review}
                        recordings={recordingProps.recordings}
                        unclassifiedCount={unclassified.length}
                        onRetryRecordings={recordingProps.onRetryRecordings}
                        onEdit={visitStep}
                        locked={locked}
                    />
                )}
                {createdCampaignId && (
                    <p role="status" className="text-sm">
                        Campaign already created:{" "}
                        <Link className="link font-mono break-all" to={`/campaigns/${createdCampaignId}`}>
                            {createdCampaignId}
                        </Link>
                        . Retry Start uses this campaign and does not create another.
                    </p>
                )}

                <div className="ff-form-actions justify-between">
                    <button
                        type="button"
                        className="btn"
                        disabled={step === 0 || locked}
                        onClick={() => {
                            setReview(null);
                            reviewRevision.current = null;
                            setError(null);
                            setStep((previous) => previous - 1);
                        }}
                    >
                        Back
                    </button>
                    {step < 5 ? (
                        <button
                            type="button"
                            className="btn btn-primary"
                            disabled={locked}
                            onClick={() => {
                                void next();
                            }}
                        >
                            {validating ? "Validating configuration…" : step === 4 ? "Review configuration" : "Next"}
                        </button>
                    ) : createdCampaignId ? (
                        <button
                            type="button"
                            className="btn btn-primary"
                            disabled={isPending || unclassified.length > 0}
                            onClick={() => {
                                void finish(true);
                            }}
                        >
                            {isPending ? "Starting campaign…" : "Retry Start"}
                        </button>
                    ) : (
                        <div className="flex gap-2 flex-wrap">
                            <button
                                type="button"
                                className="btn btn-outline"
                                disabled={locked || !review}
                                onClick={() => {
                                    void finish(false);
                                }}
                            >
                                Create Campaign
                            </button>
                            <button
                                type="button"
                                className="btn btn-primary"
                                disabled={locked || !review || unclassified.length > 0}
                                onClick={() => {
                                    void finish(true);
                                }}
                            >
                                {isPending ? "Creating campaign…" : "Create and Start"}
                            </button>
                        </div>
                    )}
                </div>
            </div>
        </form>
    );
}
