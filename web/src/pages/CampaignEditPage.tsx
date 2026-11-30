import { Link, useLocation, useParams, useNavigate } from "react-router-dom";
import { useLayoutEffect, useRef, useState } from "react";
import { replaceEqualDeep, useQueryClient } from "@tanstack/react-query";
import { queryKeys, useCampaign, useCampaignConfig, useRecordingChoices, useUpdateCampaign } from "@/hooks/queries";
import { LoadingSpinner } from "@/components/LoadingSpinner";
import { ErrorAlert } from "@/components/ErrorAlert";
import { CampaignConfigForm, type CampaignFormValues } from "@/components/CampaignConfigForm";
import { ApiClientError } from "@/api/client";
import type { Campaign, CampaignConfig, CampaignConfigSnapshot, UpdateCampaignRequest } from "@/types/api";
import { sameRecordingSelection } from "@/utils/campaignConfig";
import { useSectionScroll } from "@/hooks/useSectionScroll";
import { UnsavedChangesWarning } from "@/components/UnsavedChangesWarning";

const conflictMessage =
    "This campaign changed on the server. Your draft has been kept. Review your edits before reopening the campaign.";

function isEditable(status: string) {
    return ["CREATED", "STOPPED", "FINISHED", "FAILED"].includes(status);
}

// Older responses may omit an empty list. It represents the same settings.
function sameConfig(left: CampaignConfig, right: CampaignConfig) {
    const normalize = (config: CampaignConfig) => ({
        ...config,
        anomaly: { ...config.anomaly, regex_patterns: config.anomaly.regex_patterns ?? [] },
    });
    const baseline = normalize(left);
    return replaceEqualDeep(baseline, normalize(right)) === baseline;
}

export default function CampaignEditPage() {
    const { id } = useParams<{ id: string }>();
    return id ? <CampaignEditor key={id} id={id} /> : <ErrorAlert message="Missing campaign ID" />;
}

function CampaignEditor({ id }: { id: string }) {
    const { pathname, search } = useLocation();
    const navigate = useNavigate();
    const client = useQueryClient();
    const campaign = useCampaign(id);
    const config = useCampaignConfig(id);
    const recordings = useRecordingChoices();
    const updateMutation = useUpdateCampaign();
    const [initial, setInitial] = useState<
        (CampaignFormValues & { configRevision?: string; recordingRevision?: string }) | null
    >(null);
    const [conflict, setConflict] = useState<Error | null>(null);
    const [dirty, setDirty] = useState(false);
    const redirectAfterSave = useRef(true);
    const savedRedirect = useRef(false);
    const mounted = useRef(true);
    useLayoutEffect(() => {
        mounted.current = true;
        return () => {
            mounted.current = false;
        };
    }, []);

    const loading = campaign.isLoading || config.isLoading || recordings.isLoading;
    const issue =
        campaign.error || config.error
            ? "Failed to load campaign data"
            : !campaign.data || !config.data
              ? "Campaign not found"
              : !isEditable(campaign.data.status)
                ? `Cannot edit campaign in state: ${campaign.data.status}`
                : null;
    const ready = !loading && !issue;
    useSectionScroll({ prefix: "campaign-edit-", ready });
    // Keep this campaign's editor mounted when reauthentication clears query data.
    if (!initial && ready && campaign.data && config.data) {
        const { config_revision, ...settings } = config.data;
        setInitial({
            name: campaign.data.name,
            recording_ids: campaign.data.recording_ids ?? [],
            config: settings,
            configRevision: config_revision,
            recordingRevision: campaign.data.recording_revision,
        });
    }

    const leaveAfterSave = () => {
        savedRedirect.current = true;
        void navigate(`/campaigns/${id}`);
    };
    const handleSubmit = (req: UpdateCampaignRequest, acknowledgeSaved: () => void) => {
        if (!ready || !initial) return;
        setConflict(null);
        if (req.name === undefined && req.recording_ids === undefined && req.config === undefined) {
            acknowledgeSaved();
            if (redirectAfterSave.current) leaveAfterSave();
            return;
        }
        // Validation can finish after the queries have received a newer server version.
        const current = client.getQueryData<Campaign>(queryKeys.campaigns.detail(id));
        const snapshot = client.getQueryData<CampaignConfigSnapshot>(queryKeys.campaigns.config(id));
        if (!current || !snapshot || !isEditable(current.status)) {
            setConflict(new Error("Campaign data is no longer available for editing. Your draft has been kept."));
            return;
        }
        const { config_revision: currentRevision, ...currentConfig } = snapshot;
        const currentRecordings = current.recording_ids ?? [];
        const selectionChanged =
            initial.recordingRevision && current.recording_revision
                ? initial.recordingRevision !== current.recording_revision
                : !sameRecordingSelection(initial.recording_ids, currentRecordings);
        const draftConfig = req.config && !sameConfig(req.config, currentConfig) ? req.config : undefined;
        const draftRecordings =
            req.recording_ids && !sameRecordingSelection(req.recording_ids, currentRecordings)
                ? req.recording_ids
                : undefined;
        // Legacy snapshots remain readable, but configuration writes require a revision.
        if (draftConfig && (!initial.configRevision || !currentRevision)) {
            setConflict(new Error("The server did not provide a configuration revision. Your draft has been kept."));
            return;
        }
        if (
            (req.name !== undefined && initial.name !== current.name && req.name !== current.name) ||
            (draftRecordings && selectionChanged) ||
            (draftConfig && initial.configRevision !== currentRevision)
        ) {
            setConflict(new Error(conflictMessage));
            return;
        }
        const completeSave = (saved: Campaign, configRevision?: string) => {
            if (!mounted.current) return;
            // Rebase only submitted fields. A background refresh is not an acknowledgement.
            setInitial({
                ...initial,
                name: req.name === undefined ? initial.name : saved.name,
                recording_ids: req.recording_ids ?? initial.recording_ids,
                recordingRevision: req.recording_ids ? saved.recording_revision : initial.recordingRevision,
                config: req.config ?? initial.config,
                configRevision: req.config ? configRevision : initial.configRevision,
            });
            acknowledgeSaved();
            // A pending departure belongs to its dialog, even if Save has now succeeded.
            if (redirectAfterSave.current) leaveAfterSave();
        };
        if (req.name === undefined && !draftRecordings && !draftConfig) {
            completeSave(current, currentRevision);
            return;
        }
        updateMutation.mutate(
            {
                id,
                req: {
                    name: req.name,
                    config: draftConfig,
                    expected_config_revision: draftConfig ? initial.configRevision : undefined,
                    recording_ids: draftRecordings,
                    expected_recording_revision: draftRecordings ? initial.recordingRevision : undefined,
                },
            },
            {
                onSuccess: (saved) => completeSave(saved, draftConfig ? saved.config_revision : currentRevision),
            },
        );
    };
    const saveError =
        updateMutation.error instanceof ApiClientError &&
        ["CAMPAIGN_CONFIG_CHANGED", "CAMPAIGN_RECORDINGS_CHANGED"].includes(updateMutation.error.code)
            ? new Error(conflictMessage)
            : updateMutation.error;

    return (
        <>
            <UnsavedChangesWarning
                when={() => dirty && !savedRedirect.current}
                includeSearchChanges={false}
                message="Leaving will close the current draft. If a save request has already been sent, leaving will not cancel it. Check the result in the campaign after the request finishes."
                confirmLabel="Leave page"
                onBlocked={() => {
                    redirectAfterSave.current = false;
                }}
            />
            {loading ? <LoadingSpinner /> : issue && <ErrorAlert message={issue} />}
            {initial && (
                <div className={ready ? "w-full min-w-0 space-y-6" : "hidden"} hidden={!ready}>
                    <header className="ff-page-header">
                        <div className="min-w-0">
                            <p className="ff-page-eyebrow">02 / PARAMETERS · HTTP</p>
                            <h1 className="text-2xl font-bold">Edit Campaign</h1>
                            <p className="ff-page-intro break-words">{campaign.data?.name}</p>
                        </div>
                        <Link className="btn btn-sm" to={`/campaigns/${id}`}>
                            Back to campaign
                        </Link>
                    </header>
                    <div className="ff-settings-layout">
                        <nav aria-label="Campaign settings sections" className="ff-settings-nav">
                            <p className="ff-page-eyebrow">ON THIS PAGE</p>
                            <Link
                                to={{ pathname, search: search, hash: "#campaign-edit-recordings" }}
                                preventScrollReset
                            >
                                <strong>Recordings</strong>
                                <span>Name and seed selection</span>
                            </Link>
                            <Link to={{ pathname, search: search, hash: "#campaign-edit-target" }} preventScrollReset>
                                <strong>Target & limits</strong>
                                <span>Destination, model and saved inputs</span>
                            </Link>
                            <Link
                                to={{ pathname, search: search, hash: "#campaign-edit-mutations" }}
                                preventScrollReset
                            >
                                <strong>Mutations</strong>
                                <span>Operators and payload settings</span>
                            </Link>
                            <Link
                                to={{ pathname, search: search, hash: "#campaign-edit-detectors" }}
                                preventScrollReset
                            >
                                <strong>Detectors</strong>
                                <span>Rules for spotting anomalies</span>
                            </Link>
                            <Link to={{ pathname, search: search, hash: "#campaign-edit-triage" }} preventScrollReset>
                                <strong>Triage</strong>
                                <span>Confirmation and minimization</span>
                            </Link>
                        </nav>
                        <CampaignConfigForm
                            initialName={initial.name}
                            initialRecordingIDs={initial.recording_ids}
                            initialConfig={initial.config}
                            recordings={recordings.data?.pages.flat() ?? []}
                            recordingsError={recordings.error}
                            hasMoreRecordings={recordings.hasNextPage}
                            loadingMoreRecordings={recordings.isFetchingNextPage}
                            onLoadMoreRecordings={() => {
                                void recordings.fetchNextPage();
                            }}
                            onRetryRecordings={() => {
                                void recordings.refetch();
                            }}
                            submitLabel="Save Changes"
                            isPending={!ready || updateMutation.isPending}
                            submitError={conflict ?? (updateMutation.isError ? saveError : null)}
                            onSubmitUpdate={handleSubmit}
                            onDirtyChange={setDirty}
                            onSubmitStart={() => {
                                redirectAfterSave.current = true;
                            }}
                        />
                    </div>
                </div>
            )}
        </>
    );
}
