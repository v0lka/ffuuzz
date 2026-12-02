import { useRef, useState } from "react";
import { Link, useNavigate, useSearchParams } from "react-router-dom";
import { useCreateCampaign, useRecording, useStartCampaign, useRecordingChoices } from "@/hooks/queries";
import { ApiClientError } from "@/api/client";
import { LoadingSpinner } from "@/components/LoadingSpinner";
import { CampaignWizard } from "@/components/CampaignWizard";
import type { CampaignFormValues } from "@/components/CampaignConfigForm";
import { CampaignCreationStatus } from "@/components/CampaignCreationStatus";
import { isUUID } from "@/utils/id";

export default function CampaignCreatePage() {
    const [params] = useSearchParams();
    const requestedID = params.get("recording_id") ?? "";
    return <CampaignDraft key={requestedID} requestedID={requestedID} />;
}

function CampaignDraft({ requestedID }: { requestedID: string }) {
    const navigate = useNavigate();
    const createMutation = useCreateCampaign();
    const startMutation = useStartCampaign();
    const recordings = useRecordingChoices();
    const requestedRecording = useRecording(isUUID(requestedID) ? requestedID.toLowerCase() : "");
    const createdID = useRef<string | undefined>(undefined);
    const inFlight = useRef(false);
    const startIntent = useRef(false);
    const [createdCampaignId, setCreatedCampaignId] = useState<string>();
    const [pending, setPending] = useState(false);
    const [error, setError] = useState<Error | null>(null);

    // Once creation succeeds, every retry targets the acknowledged campaign ID.
    const finish = async (values: CampaignFormValues | undefined, start: boolean) => {
        if (inFlight.current) return;
        inFlight.current = true;
        setPending(true);
        setError(null);
        startIntent.current = start;
        try {
            let id = createdID.current;
            if (!id) {
                const campaign = values ? await createMutation.mutateAsync(values) : await createMutation.retry();
                if (!campaign.id) throw new Error("The server returned no campaign ID.");
                id = campaign.id;
                createdID.current = id;
                setCreatedCampaignId(id);
            }
            if (start) await startMutation.mutateAsync(id);
            navigate(`/campaigns/${id}`);
        } catch (cause) {
            if (createdID.current && cause instanceof ApiClientError && cause.code === "ALREADY_RUNNING")
                navigate(`/campaigns/${createdID.current}`);
            else if (createdID.current)
                setError(cause instanceof Error ? cause : new Error("Could not start the created campaign."));
        } finally {
            inFlight.current = false;
            setPending(false);
        }
    };

    if (recordings.isLoading || requestedRecording.isLoading) return <LoadingSpinner />;
    const chosen = requestedRecording.data;
    const choices = recordings.data?.pages.flat() ?? [];
    return (
        <div className="w-full min-w-0 space-y-6">
            <header className="ff-page-header">
                <div className="min-w-0">
                    <p className="ff-page-eyebrow">02 / SETUP · HTTP</p>
                    <h1 className="text-2xl font-bold">New Campaign</h1>
                    <p className="ff-page-intro">
                        Choose saved traffic, configure the checks and review the validated settings before creating
                        your campaign.
                    </p>
                </div>
                <Link className="btn btn-sm" to="/campaigns">
                    All campaigns
                </Link>
            </header>
            {requestedID && !chosen && (
                <p role="status" className="text-sm text-warning">
                    The linked recording could not be selected. Choose a saved recording below.
                </p>
            )}
            {!createdCampaignId && (
                <CampaignCreationStatus
                    {...createMutation}
                    onRetry={() => {
                        void finish(undefined, startIntent.current);
                    }}
                    onNewAttempt={() => {
                        createMutation.newAttempt();
                        startIntent.current = false;
                        setError(null);
                    }}
                    onPause={createMutation.pause}
                />
            )}
            <CampaignWizard
                recordings={chosen ? [chosen, ...choices.filter((recording) => recording.id !== chosen.id)] : choices}
                initialRecordingID={chosen?.id}
                recordingsError={recordings.error}
                hasMoreRecordings={recordings.hasNextPage}
                loadingMoreRecordings={recordings.isFetchingNextPage}
                onLoadMoreRecordings={() => {
                    void recordings.fetchNextPage();
                }}
                onRetryRecordings={() => {
                    void recordings.refetch();
                }}
                isPending={pending || createMutation.isPending}
                creationLocked={!!createMutation.attempt}
                submitError={error}
                createdCampaignId={createdCampaignId}
                canDiscardDraft={() => !inFlight.current && !createdID.current && !createMutation.attempt}
                onFinish={finish}
            />
        </div>
    );
}
