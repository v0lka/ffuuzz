import { useEffect } from "react";
import { useMutation, useQuery, useQueryClient, type QueryClient } from "@tanstack/react-query";
import * as campaigns from "@/api/campaigns";
import { ApiClientError } from "@/api/client";
import { assertCurrentAPIAccess, getAPIAccessRevision } from "@/api/access";
import { getCreationOperation, readCreationOperation, type ResourceCreationKind } from "@/api/resourceCreation";
import { operationRead as creationRead } from "@/api/operationTransport";
import { getCrawl, startCrawl } from "@/api/crawl";
import type { CrawlConfig, CrawlJob } from "@/types/crawl";
import { operationActive } from "@/api/campaignCommands";
import type { Campaign, CreateCampaignRequest } from "@/types/api";
import type { Operation } from "@/types/control-api.generated";

export interface CreationAttempt {
    key: string;
    receipt?: Operation;
    persistent: boolean;
}
type QuickRequest = Parameters<typeof campaigns.quickCreateCampaign>[0];
type RequestFor<K> = K extends "start_crawl"
    ? CrawlConfig
    : K extends "create_campaign"
      ? CreateCampaignRequest
      : QuickRequest;
type ResourceFor<K> = K extends "start_crawl" ? CrawlJob : Campaign;
const queryKey = (kind: ResourceCreationKind) => ["local-command", "resource-creation", kind] as const;
const storageKey = (kind: ResourceCreationKind) =>
    `ffuuzz.${kind === "start_crawl" ? "crawl" : "campaign"}-creation.v1:${kind}`;
// Frozen request bytes stay in memory, outside persisted receipts and query keys.
const drafts = new WeakMap<QueryClient, Map<string, string>>();
const active = new WeakMap<
    QueryClient,
    Map<
        ResourceCreationKind,
        { promise: Promise<Campaign | CrawlJob>; controller: AbortController; acceptance: AbortController }
    >
>();
class CreationStateError extends Error {}

function load(kind: ResourceCreationKind): CreationAttempt | null {
    try {
        const raw = sessionStorage.getItem(storageKey(kind));
        if (!raw || raw.length > 4096) return null;
        const value = JSON.parse(raw) as CreationAttempt;
        if (!value || typeof value.key !== "string" || !/^[\x21-\x7e]{1,128}$/.test(value.key)) return null;
        return {
            key: value.key,
            persistent: true,
            ...(value.receipt ? { receipt: readCreationOperation(value.receipt, kind) } : {}),
        };
    } catch {
        return null;
    }
}

export function creationErrorMessage(code?: string, kind: ResourceCreationKind = "create_campaign") {
    if (kind === "start_crawl") {
        const messages: Record<string, string> = {
            CRAWLER_BUSY: "Another crawl is active. Check its status before beginning a new attempt.",
            INVALID_CONFIG: "Review the crawl target, scope, authentication and resource limits before a new attempt.",
            INVALID_REQUEST: "Review the crawl settings before a new attempt.",
            NOT_FOUND: "The created crawl job could not be found.",
            UNAUTHORIZED: "API access is required to start or observe this crawl.",
            RESOURCE_LIMIT: "The server cannot accept more work right now.",
        };
        if (code && Object.prototype.hasOwnProperty.call(messages, code)) return messages[code]!;
        if (code !== "IDEMPOTENCY_CONFLICT" && code !== "INVALID_REQUEST_KEY")
            return "Crawl start could not be completed. Check the operation and server settings.";
    }
    const messages: Record<string, string> = {
        NO_RECORDINGS: "No recordings match this filter. Review the recording selection before a new attempt.",
        INVALID_CONFIG: "The campaign configuration is invalid. Edit and validate it before a new attempt.",
        INVALID_REQUEST: "Review the campaign name, recordings and configuration before a new attempt.",
        NOT_FOUND: "A selected recording or the created campaign could not be found.",
        IDEMPOTENCY_CONFLICT:
            "This attempt's key is already bound to a different request. Review the saved attempt before continuing.",
        INVALID_REQUEST_KEY: "The server rejected this attempt's identity. Review the saved attempt before continuing.",
        UNAUTHORIZED: "API access is required to create or observe this campaign.",
        RESOURCE_LIMIT: "The server cannot accept more work right now.",
    };
    return code && Object.prototype.hasOwnProperty.call(messages, code)
        ? messages[code]!
        : "Campaign creation could not be completed. Check the operation and server settings.";
}

function delay(signal: AbortSignal) {
    return new Promise<void>((resolve, reject) => {
        const abort = () => {
            clearTimeout(timer);
            reject(new DOMException("Observation paused", "AbortError"));
        };
        const timer = setTimeout(() => {
            signal.removeEventListener("abort", abort);
            resolve();
        }, 2000);
        if (signal.aborted) abort();
        else signal.addEventListener("abort", abort, { once: true });
    });
}

// Campaigns and crawls share one attempt journal, frozen draft and bounded observer.
export function useResourceCreation<K extends ResourceCreationKind>(kind: K) {
    const noun = kind === "start_crawl" ? "crawl" : "campaign";
    const label = kind === "start_crawl" ? "Crawl start" : "Campaign creation";
    const client = useQueryClient();
    const attempt = useQuery({
        queryKey: queryKey(kind),
        queryFn: () => load(kind),
        initialData: () => load(kind),
        enabled: false,
        staleTime: Infinity,
        gcTime: Infinity,
    });
    const current = () => {
        const cached = client.getQueryData<CreationAttempt | null>(queryKey(kind));
        return cached === undefined ? load(kind) : cached;
    };
    const save = (value: Omit<CreationAttempt, "persistent">) => {
        let persistent = false;
        try {
            sessionStorage.setItem(storageKey(kind), JSON.stringify(value));
            persistent = true;
        } catch {
            /* Memory still retains the attempt. */
        }
        const saved = { ...value, persistent };
        client.setQueryData(queryKey(kind), saved);
        return saved;
    };
    const refresh = () => {
        if (kind === "start_crawl") return;
        void client.invalidateQueries({ queryKey: ["campaigns"] });
        void client.invalidateQueries({ queryKey: ["dashboard", "summary"] });
    };
    useEffect(
        () => () => {
            active.get(client)?.get(kind)?.controller.abort();
        },
        [client, kind],
    );

    const mutation = useMutation({
        retry: false,
        mutationFn: (request: RequestFor<K> | undefined): Promise<ResourceFor<K>> => {
            let snapshots = drafts.get(client);
            if (!snapshots) {
                snapshots = new Map();
                drafts.set(client, snapshots);
            }
            let saved = current();
            const body = request === undefined ? undefined : JSON.stringify(request);
            if (saved && body !== undefined && snapshots.get(saved.key) !== body) {
                return Promise.reject(
                    new CreationStateError(
                        snapshots.has(saved.key)
                            ? "The draft changed. Retry the saved attempt, or explicitly edit as a new attempt."
                            : "The original draft is no longer in memory. Continue checking its receipt, or explicitly begin a new attempt.",
                    ),
                );
            }
            let pending = active.get(client);
            if (!pending) {
                pending = new Map();
                active.set(client, pending);
            }
            const existing = pending.get(kind);
            if (existing) return existing.promise as Promise<ResourceFor<K>>;
            if (!saved) {
                if (body === undefined)
                    return Promise.reject(new CreationStateError(`Enter a ${noun} draft before creating.`));
                const bytes = crypto.getRandomValues(new Uint8Array(16));
                const key = "ffuuzz-create-" + Array.from(bytes, (byte) => byte.toString(16).padStart(2, "0")).join("");
                snapshots.set(key, body);
                saved = save({ key });
            }
            const original = snapshots.get(saved.key);
            if (!saved.receipt && !original)
                return Promise.reject(
                    new CreationStateError(
                        `Acceptance is unknown and the original draft is no longer in memory. Check existing ${noun}s before explicitly beginning a new attempt.`,
                    ),
                );
            const controller = new AbortController();
            // Campaign navigation may capture a bounded late receipt; explicit Pause cancels both reads.
            const acceptance = kind === "start_crawl" ? controller : new AbortController();
            let phase = saved.receipt ? "observe" : "submit";
            const run = async (): Promise<ResourceFor<K>> => {
                let receipt = saved.receipt;
                if (!receipt) {
                    // Reconstruct only from the frozen bytes, never from a changed form.
                    const draft: unknown = JSON.parse(original!);
                    receipt =
                        kind === "start_crawl"
                            ? await startCrawl(draft as CrawlConfig, saved.key, acceptance.signal)
                            : kind === "create_campaign"
                              ? await campaigns.createCampaign(
                                    draft as CreateCampaignRequest,
                                    saved.key,
                                    acceptance.signal,
                                )
                              : await campaigns.quickCreateCampaign(
                                    draft as QuickRequest,
                                    saved.key,
                                    acceptance.signal,
                                );
                    receipt = readCreationOperation(receipt, kind);
                    save({ key: saved.key, receipt });
                    refresh();
                }
                phase = "observe";
                for (let count = 0; operationActive(receipt); count++) {
                    if (controller.signal.aborted) throw new DOMException("Observation paused", "AbortError");
                    if (count >= 150)
                        throw new CreationStateError(
                            `Checking timed out. The server may still be creating the ${noun}. Continue checking this attempt.`,
                        );
                    if (count > 0) await delay(controller.signal);
                    receipt = await getCreationOperation(kind, receipt, controller.signal);
                    save({ key: saved.key, receipt });
                }
                refresh();
                if (receipt.status !== "COMPLETED")
                    throw new CreationStateError(
                        `${label} ${receipt.status === "INTERRUPTED" ? "was interrupted" : "failed"}${receipt.error_code ? ` (${receipt.error_code})` : ""}. ${creationErrorMessage(receipt.error_code, kind)}`,
                    );
                phase = "load";
                if (controller.signal.aborted) throw new DOMException("Observation paused", "AbortError");
                const accessRevision = getAPIAccessRevision();
                const resource = await creationRead<Campaign | CrawlJob>(
                    (signal) =>
                        kind === "start_crawl"
                            ? getCrawl(receipt.resource_id!, signal)
                            : campaigns.getCampaign(receipt.resource_id!, signal),
                    controller.signal,
                );
                // Keep the receipt, but never publish an old credential's resource.
                assertCurrentAPIAccess(accessRevision);
                client.setQueryData(
                    kind === "start_crawl" ? ["crawl", resource.id] : ["campaigns", "detail", resource.id],
                    resource,
                );
                return resource as ResourceFor<K>;
            };
            const promise = run()
                .catch((error: unknown) => {
                    if (error instanceof CreationStateError) throw error;
                    if (error instanceof DOMException && error.name === "AbortError" && phase !== "submit")
                        throw new CreationStateError(
                            "Checking paused or timed out. Accepted creation continues on the server. Continue checking this attempt.",
                        );
                    if (error instanceof ApiClientError) {
                        const code = /^[A-Z][A-Z0-9_]{0,63}$/.test(error.code) ? error.code : "CREATION_ERROR";
                        throw new ApiClientError(error.status, {
                            error: code,
                            message: creationErrorMessage(code, kind),
                            request_id: /^[A-Za-z0-9_-]{1,80}$/.test(error.requestId) ? error.requestId : "",
                        });
                    }
                    throw new CreationStateError(
                        phase === "submit"
                            ? "Acceptance is unknown because the creation receipt could not be read. Retry this same attempt."
                            : phase === "load"
                              ? `Creation completed, but the ${noun} could not be loaded. Continue checking this attempt.`
                              : "Creation updates could not be read. Accepted work continues on the server. Continue checking this attempt.",
                    );
                })
                .finally(() => {
                    pending.delete(kind);
                });
            pending.set(kind, { promise, controller, acceptance });
            return promise;
        },
    });

    return {
        ...mutation,
        attempt: attempt.data,
        receipt: attempt.data?.receipt,
        hasDraft: !!attempt.data && !!drafts.get(client)?.has(attempt.data.key),
        retry: () => mutation.mutateAsync(undefined),
        pause: () => {
            const pending = active.get(client)?.get(kind);
            pending?.controller.abort();
            pending?.acceptance.abort();
        },
        newAttempt: () => {
            if (active.get(client)?.has(kind)) return;
            // Explicit replacement keeps the previous key/receipt for diagnostics, never its body.
            const previous = current();
            if (previous) drafts.get(client)?.delete(previous.key);
            try {
                if (previous) sessionStorage.setItem(`${storageKey(kind)}:previous`, JSON.stringify(previous));
                sessionStorage.removeItem(storageKey(kind));
            } catch {
                /* The current in-memory draft remains editable. */
            }
            client.setQueryData(queryKey(kind), null);
            mutation.reset();
        },
    };
}
