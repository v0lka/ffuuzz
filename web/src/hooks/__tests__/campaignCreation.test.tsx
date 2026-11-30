import { act, renderHook, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { useCampaignCreation } from "../campaignCreation";
import { readCreationOperation, type CampaignCreationKind } from "@/api/campaignCreation";
import { campaignFixture } from "@/test/api-fixtures";
import { creationFixture, createdCampaignId } from "@/test/campaign-creation-fixtures";
import { campaignCommandResponse } from "@/test/campaign-command-fixtures";
import { defaultCampaignConfig } from "@/utils/campaignConfig";
import type { Operation } from "@/types/control-api.generated";
import { setAPIToken } from "@/api/access";

const fetcher = vi.fn();
const reply = (value: unknown, status = 200) => new Response(JSON.stringify(value), { status });
const ordinary = () => ({ name: "Saved draft", recording_ids: ["recording-1"], config: structuredClone(defaultCampaignConfig) });
const quick = () => ({ name: "Quick draft", filter: { scheme: "https", host: "example.test", port: 443, path_prefix: "/api" } });
const posts = () => fetcher.mock.calls.filter(([, init]) => init.method === "POST");
let kind: CampaignCreationKind;
let submit: () => Promise<Response>;
let observe: (init: RequestInit) => Promise<Response>;
let read: () => Promise<Response>;
const receipt = (changes: Partial<Operation> = {}) => ({ ...creationFixture, kind, ...changes });
const campaign = { ...campaignFixture, id: createdCampaignId, status: "CREATED" as const };
const clients: QueryClient[] = [];
function show(client = new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: Infinity }, mutations: { retry: false } } })) {
    clients.push(client);
    const wrapper = ({ children }: { children: React.ReactNode }) => <QueryClientProvider client={client}>{children}</QueryClientProvider>;
    return { ...renderHook(() => useCampaignCreation(kind), { wrapper }), client };
}
beforeEach(() => {
    kind = "create_campaign";
    submit = async () => campaignCommandResponse(receipt());
    observe = async () => reply(receipt());
    read = async () => reply(campaign);
    fetcher.mockReset().mockImplementation(async (url: string, init: RequestInit) => {
        if (init.method === "POST") return submit();
        if (url === `/api/v1/operations/${creationFixture.id}`) return observe(init);
        if (url === `/api/v1/campaigns/${createdCampaignId}`) return read();
        throw new Error(`Unexpected request ${url}`);
    });
    vi.stubGlobal("fetch", fetcher);
});
afterEach(() => { for (const client of clients.splice(0)) client.clear(); setAPIToken(""); vi.useRealTimers(); vi.unstubAllGlobals(); });

it("keeps the creation receipt but never caches a late resource from the old access", async () => {
    let finish!: (value: Response) => void;
    read = () => new Promise<Response>(resolve => { finish = resolve; });
    const { result, client } = show();
    let pending!: Promise<unknown>;
    act(() => { pending = result.current.mutateAsync(ordinary()).catch(error => error); });
    await waitFor(() => expect(finish).toBeDefined());
    act(() => { setAPIToken("replacement"); });
    await act(async () => {
        finish(reply(campaign));
        expect(await pending).toBeInstanceOf(Error);
    });
    expect(client.getQueryData(["campaigns", "detail", campaign.id])).toBeUndefined();
    await waitFor(() => expect(result.current.receipt?.id).toBe(creationFixture.id));
    read = async () => reply(campaign);
    await act(async () => { await expect(result.current.retry()).resolves.toEqual(campaign); });
    expect(posts()).toHaveLength(1);
});

describe.each(["create_campaign", "quick_create_campaign"] as const)("%s attempt", action => {
    it("pauses an in-flight acceptance read and retains its unknown attempt", async () => {
        kind = action;
        let signal: AbortSignal | undefined;
        fetcher.mockImplementation((_url: string, init: RequestInit) => {
            signal = init.signal ?? undefined;
            return new Promise<Response>((_resolve, reject) => {
                signal!.addEventListener("abort", () => reject(new DOMException("Observation paused", "AbortError")), { once: true });
            });
        });
        const { result } = show();
        let pending!: Promise<unknown>;
        act(() => { pending = result.current.mutateAsync(action === "create_campaign" ? ordinary() : quick()).catch(error => error); });
        await waitFor(() => expect(signal).toBeDefined());
        const first = posts()[0]![1];
        await act(async () => { result.current.pause(); await pending; });
        expect(signal!.aborted).toBe(true);
        await waitFor(() => expect(result.current.isPending).toBe(false));
        expect(result.current.attempt?.key).toBe(first.headers["idempotency-key"]);
        expect(result.current.receipt).toBeUndefined();
        expect(posts()).toHaveLength(1);
    });
    it("retries a lost response with exactly the original key and body, without starting the campaign", async () => {
        kind = action;
        let lost = true;
        submit = async () => { if (lost) throw new TypeError("private diagnostics"); return campaignCommandResponse(receipt()); };
        const { result } = show();
        const draft = action === "create_campaign" ? ordinary() : quick();
        await act(async () => { await expect(result.current.mutateAsync(draft)).rejects.toThrow("Acceptance is unknown"); });
        const first = posts()[0]![1]; lost = false;
        draft.name = "Changed after sending";
        await act(async () => { expect(await result.current.retry()).toEqual(campaign); });
        expect(posts()).toHaveLength(2);
        expect(posts()[1]![1].headers).toEqual(first.headers); expect(posts()[1]![1].body).toBe(first.body);
        expect(JSON.parse(first.body).name).not.toBe(draft.name);
        expect(first.headers["idempotency-key"]).toMatch(/^ffuuzz-create-/);
        expect(posts().map(([url]) => url)).toEqual(Array(2).fill(`/api/v1/campaigns${action === "quick_create_campaign" ? "/quick" : ""}`));
    });
    it("requires an explicit new attempt for a changed draft and rotates the key only then", async () => {
        kind = action; submit = async () => { throw new TypeError("lost"); };
        const { result } = show(); const draft = action === "create_campaign" ? ordinary() : quick();
        await act(async () => { await expect(result.current.mutateAsync(draft)).rejects.toThrow(); });
        const key = posts()[0]![1].headers["idempotency-key"];
        await act(async () => { await expect(result.current.mutateAsync({ ...draft, name: "New name" })).rejects.toThrow("draft changed"); });
        expect(posts()).toHaveLength(1);
        act(() => result.current.newAttempt()); submit = async () => campaignCommandResponse(receipt());
        await act(async () => { await result.current.mutateAsync({ ...draft, name: "New name" }); });
        expect(posts()).toHaveLength(2); expect(posts()[1]![1].headers["idempotency-key"]).not.toBe(key);
        expect(JSON.parse(posts()[1]![1].body).name).toBe("New name");
    });
});

it("does not read a reserved campaign until COMPLETED and resumes with GET after an observation failure", async () => {
    submit = async () => campaignCommandResponse(receipt({ status: "QUEUED" }));
    observe = async () => { throw new TypeError("private read error"); };
    const { result, client } = show();
    client.setQueryData(["campaigns", "list"], []); client.setQueryData(["dashboard", "summary"], {});
    await act(async () => { await expect(result.current.mutateAsync(ordinary())).rejects.toThrow("updates could not be read"); });
    expect(fetcher.mock.calls.some(([url]) => url === `/api/v1/campaigns/${createdCampaignId}`)).toBe(false);
    await waitFor(() => expect(result.current.receipt?.status).toBe("QUEUED"));
    expect(client.getQueryState(["campaigns", "list"])?.isInvalidated).toBe(true);
    expect(client.getQueryState(["dashboard", "summary"])?.isInvalidated).toBe(true);
    observe = async () => reply(receipt());
    await act(async () => { expect(await result.current.retry()).toEqual(campaign); });
    expect(posts()).toHaveLength(1); await waitFor(() => expect(result.current.receipt?.status).toBe("COMPLETED"));
});

it.each(["FAILED", "INTERRUPTED"])("keeps a %s attempt and its diagnostic ID without creating again", async status => {
    submit = async () => campaignCommandResponse(receipt({ status: "QUEUED" }));
    observe = async () => reply({ ...receipt({ status, error_code: "NO_RECORDINGS" }), result: { config: "private" } });
    const { result } = show();
    await act(async () => { await expect(result.current.mutateAsync(ordinary())).rejects.toThrow(/failed|interrupted/); });
    await waitFor(() => expect(result.current.receipt?.resource_id).toBe(createdCampaignId)); expect(result.current.receipt).not.toHaveProperty("result");
    await act(async () => { await expect(result.current.retry()).rejects.toThrow("NO_RECORDINGS"); });
    expect(posts()).toHaveLength(1); expect(fetcher.mock.calls.some(([url]) => url === `/api/v1/campaigns/${createdCampaignId}`)).toBe(false);
    expect(JSON.stringify(sessionStorage)).not.toContain("private");
});

it("retries a failed final campaign read using GET only", async () => {
    read = async () => reply({ ...campaign, id: "wrong-id" });
    const { result } = show();
    await act(async () => { await expect(result.current.mutateAsync(ordinary())).rejects.toThrow("campaign could not be loaded"); });
    await waitFor(() => expect(result.current.receipt?.status).toBe("COMPLETED")); read = async () => reply(campaign);
    await act(async () => { expect(await result.current.retry()).toEqual(campaign); });
    expect(posts()).toHaveLength(1);
});

it("keeps the accepted receipt after an empty operation read", async () => {
    submit = async () => campaignCommandResponse(receipt({ status: "QUEUED" }));
    observe = async () => new Response(null, { status: 204 });
    const { result } = show();
    await act(async () => { await expect(result.current.mutateAsync(ordinary())).rejects.toThrow("updates could not be read"); });
    await waitFor(() => expect(result.current.receipt?.status).toBe("QUEUED"));
    observe = async () => reply(receipt());
    await act(async () => { await result.current.retry(); }); expect(posts()).toHaveLength(1);
});

it("keeps the reserved identity through a missing ID followed by a different ID", async () => {
    const otherId = "80000000-0000-4000-8000-000000000001";
    submit = async () => campaignCommandResponse(receipt({ status: "QUEUED" }));
    observe = async () => reply(receipt({ status: "RUNNING", resource_id: undefined }));
    const { result } = show();
    await act(async () => { await expect(result.current.mutateAsync(ordinary())).rejects.toThrow("updates could not be read"); });
    await waitFor(() => expect(result.current.receipt?.resource_id).toBe(createdCampaignId));
    observe = async () => reply(receipt({ resource_id: otherId }));
    await act(async () => { await expect(result.current.retry()).rejects.toThrow("updates could not be read"); });
    expect(result.current.receipt?.resource_id).toBe(createdCampaignId);
    expect(fetcher.mock.calls.some(([url]) => url === `/api/v1/campaigns/${otherId}`)).toBe(false);
    observe = async () => reply(receipt());
    await act(async () => { expect(await result.current.retry()).toEqual(campaign); }); expect(posts()).toHaveLength(1);
});

it("cancels only observation on unmount, then resumes the saved receipt without another POST", async () => {
    let readSignal: AbortSignal | undefined;
    submit = async () => campaignCommandResponse(receipt({ status: "QUEUED" }));
    observe = async init => new Promise((_resolve, reject) => {
        readSignal = init.signal as AbortSignal;
        readSignal.addEventListener("abort", () => reject(new DOMException("paused", "AbortError")), { once: true });
    });
    const first = show(); let rejected: unknown;
    act(() => { void first.result.current.mutateAsync(ordinary()).catch(error => { rejected = error; }); });
    await waitFor(() => expect(readSignal).toBeDefined()); first.unmount();
    await waitFor(() => expect(rejected).toBeInstanceOf(Error)); expect(readSignal?.aborted).toBe(true);
    observe = async () => reply(receipt()); const second = show(first.client);
    await act(async () => { expect(await second.result.current.retry()).toEqual(campaign); });
    expect(posts()).toHaveLength(1); expect(fetcher.mock.calls.some(([url]) => /stop|cancel|start/.test(url))).toBe(false);
});

it("records acceptance even when the page is closed while the POST is pending", async () => {
    let resolve!: (value: Response) => void;
    submit = () => new Promise<Response>(done => { resolve = done; });
    const first = show(); let ended = false;
    act(() => { void first.result.current.mutateAsync(ordinary()).catch(() => { ended = true; }); });
    await waitFor(() => expect(posts()).toHaveLength(1)); first.unmount();
    await act(async () => { resolve(campaignCommandResponse(receipt({ status: "QUEUED" }))); });
    await waitFor(() => expect(ended).toBe(true));
    const second = show(first.client); expect(second.result.current.receipt?.status).toBe("QUEUED");
    await act(async () => { await second.result.current.retry(); }); expect(posts()).toHaveLength(1);
});

it("restores only safe receipt metadata after a reload and never starts automatically", async () => {
    sessionStorage.setItem("ffuuzz.campaign-creation.v1:create_campaign", JSON.stringify({ key: "saved-key", receipt: { ...receipt({ status: "QUEUED" }), result: { config: "private config" } } }));
    const { result } = show(); expect(result.current.hasDraft).toBe(false);
    await act(async () => { await expect(result.current.mutateAsync(ordinary())).rejects.toThrow("original draft"); });
    await act(async () => { expect(await result.current.retry()).toEqual(campaign); });
    expect(posts()).toHaveLength(0); expect(result.current.receipt).not.toHaveProperty("result");
    expect(sessionStorage.getItem("ffuuzz.campaign-creation.v1:create_campaign")).not.toContain("private");
});

it("does not bind an unknown restored key to a replacement body", async () => {
    sessionStorage.setItem("ffuuzz.campaign-creation.v1:create_campaign", JSON.stringify({ key: "unknown-key" }));
    const { result } = show();
    await act(async () => { await expect(result.current.mutateAsync(ordinary())).rejects.toThrow("original draft"); });
    await act(async () => { await expect(result.current.retry()).rejects.toThrow("Acceptance is unknown"); });
    expect(fetcher).not.toHaveBeenCalled();
});

it("deduplicates simultaneous submissions and never persists private request bytes", async () => {
    const first = show(); const second = show(first.client); const draft = ordinary(); draft.config.mutations.header_dictionary = { Authorization: ["private-token"] };
    await act(async () => { const results = await Promise.all([first.result.current.mutateAsync(draft), second.result.current.mutateAsync(draft)]); expect(results).toEqual([campaign, campaign]); });
    expect(posts()).toHaveLength(1);
    expect(sessionStorage.getItem("ffuuzz.campaign-creation.v1:create_campaign")).not.toContain("private-token");
    const attempts = first.client.getQueryCache().findAll({ queryKey: ["local-command", "resource-creation"] });
    expect(attempts).not.toHaveLength(0);
    expect(JSON.stringify(attempts.map(query => query.state.data))).not.toContain("private-token");
});

// Creation owns its singleflight until the completed campaign itself has loaded.
it("shares a creation through its final GET and prevents replacement while that GET is pending", async () => {
    let finish!: (value: Response) => void;
    read = () => new Promise<Response>(resolve => { finish = resolve; });
    const first = show(), second = show(first.client); const draft = ordinary();
    draft.config.mutations.header_dictionary = { Authorization: ["private-final-read-token"] };
    let original!: Promise<unknown>, repeated!: Promise<unknown>;
    act(() => { original = first.result.current.mutateAsync(draft); });
    await waitFor(() => expect(fetcher.mock.calls.filter(([url]) => url === `/api/v1/campaigns/${createdCampaignId}`)).toHaveLength(1));
    expect(first.result.current.receipt?.status).toBe("COMPLETED"); expect(first.result.current.isPending).toBe(true);
    act(() => { repeated = second.result.current.retry(); first.result.current.newAttempt(); });
    await waitFor(() => expect(second.result.current.isPending).toBe(true));
    expect(first.result.current.attempt).toBeTruthy(); expect(posts()).toHaveLength(1);
    expect(fetcher.mock.calls.filter(([url]) => url === `/api/v1/campaigns/${createdCampaignId}`)).toHaveLength(1);
    expect(JSON.stringify(sessionStorage)).not.toContain("private-final-read-token");
    await act(async () => { finish(reply(campaign)); expect(await Promise.all([original, repeated])).toEqual([campaign, campaign]); });
    act(() => first.result.current.newAttempt());
    await waitFor(() => expect(first.result.current.attempt).toBeNull());
    first.unmount(); second.unmount();
});

it("bounds observation time, preserving the receipt and key for continuation", async () => {
    vi.useFakeTimers(); submit = async () => campaignCommandResponse(receipt({ status: "QUEUED" }));
    observe = async () => reply(receipt({ status: "RUNNING" }));
    const { result } = show(); let failure: Error | undefined;
    act(() => { void result.current.mutateAsync(ordinary()).catch(error => { failure = error; }); });
    await act(async () => { await vi.advanceTimersByTimeAsync(300_000); });
    expect(failure?.message).toContain("timed out"); expect(result.current.receipt?.status).toBe("RUNNING"); expect(posts()).toHaveLength(1);
    observe = async () => reply(receipt());
    await act(async () => { expect(await result.current.retry()).toEqual(campaign); }); expect(posts()).toHaveLength(1);
});

it("bounds a lost POST acknowledgement and reuses the original attempt after its deadline", async () => {
    vi.useFakeTimers();
    fetcher.mockImplementationOnce(async (_url: string, init: RequestInit) => new Promise((_resolve, reject) => {
        init.signal!.addEventListener("abort", () => reject(new DOMException("timeout", "AbortError")), { once: true });
    }));
    const { result } = show(); let failure: Error | undefined;
    act(() => { void result.current.mutateAsync(ordinary()).catch(error => { failure = error; }); });
    await act(async () => { await vi.advanceTimersByTimeAsync(10_000); });
    expect(failure?.message).toContain("Acceptance is unknown"); const first = posts()[0]![1];
    await act(async () => { await result.current.retry(); });
    expect(posts()).toHaveLength(2); expect(posts()[1]![1].headers).toEqual(first.headers); expect(posts()[1]![1].body).toBe(first.body);
});

it("keeps a conflicting key and exposes only safe error details", async () => {
    submit = async () => reply({ error: "IDEMPOTENCY_CONFLICT", message: "private database information", request_id: "creation-conflict" }, 409);
    const { result } = show();
    await act(async () => { await expect(result.current.mutateAsync(ordinary())).rejects.toMatchObject({ code: "IDEMPOTENCY_CONFLICT", requestId: "creation-conflict" }); });
    await waitFor(() => expect(result.current.error).toBeTruthy());
    expect(result.current.error?.message).not.toContain("private database"); const key = posts()[0]![1].headers["idempotency-key"];
    await act(async () => { await expect(result.current.retry()).rejects.toThrow("different request"); });
    expect(posts()[1]![1].headers["idempotency-key"]).toBe(key);
});

it("retains the key when reading the accepted JSON body fails", async () => {
    submit = async () => new Response('{"broken":', { status: 202, headers: { Location: `/api/v1/operations/${creationFixture.id}` } });
    const { result } = show();
    await act(async () => { await expect(result.current.mutateAsync(ordinary())).rejects.toThrow("Acceptance is unknown"); });
    const key = posts()[0]![1].headers["idempotency-key"];
    submit = async () => campaignCommandResponse(receipt());
    await act(async () => { await result.current.retry(); }); expect(posts()[1]![1].headers["idempotency-key"]).toBe(key);
});

describe("creation receipt boundary", () => {
    it.each([
        ["wrong kind", { ...creationFixture, kind: "start_campaign" }],
        ["missing resource", { ...creationFixture, resource_id: undefined }],
        ["invalid resource", { ...creationFixture, resource_id: "../../other" }],
        ["invalid status", { ...creationFixture, status: "SUCCESS" }],
        ["invalid identity", { ...creationFixture, id: "operation\nother" }],
    ])("retains the attempt after %s and retries the same key", async (_name, value) => {
        submit = async () => campaignCommandResponse(value as Operation);
        const { result } = show();
        await act(async () => { await expect(result.current.mutateAsync(ordinary())).rejects.toThrow("Acceptance is unknown"); });
        const first = posts()[0]![1]; submit = async () => campaignCommandResponse(receipt());
        await act(async () => { await result.current.retry(); });
        expect(posts()[1]![1].body).toBe(first.body); expect(posts()[1]![1].headers).toEqual(first.headers);
    });
    it.each([null, "/api/v1/operations/other", "https://elsewhere.test/api/v1/operations/create-operation"])("rejects Location %j without following it", async location => {
        submit = async () => new Response(JSON.stringify(receipt()), { status: 202, headers: location ? { Location: location } : {} });
        const { result } = show();
        await act(async () => { await expect(result.current.mutateAsync(ordinary())).rejects.toThrow("Acceptance is unknown"); });
        expect(fetcher).toHaveBeenCalledOnce(); await waitFor(() => expect(result.current.attempt?.key).toBeTruthy());
    });
    it("rejects changing operation/resource identities and projects private results away", () => {
        expect(() => readCreationOperation(creationFixture, kind, "different-operation")).toThrow("invalid");
        expect(() => readCreationOperation(creationFixture, kind, creationFixture.id, "80000000-0000-4000-8000-000000000001")).toThrow("invalid");
        expect(() => readCreationOperation({ ...creationFixture, status: "RUNNING", resource_id: undefined }, kind, creationFixture.id, createdCampaignId)).toThrow("invalid");
        expect(readCreationOperation({ ...creationFixture, result: { token: "private" }, config: "private" }, kind)).toEqual(creationFixture);
    });
});
