import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { createMemoryRouter, RouterProvider, type InitialEntry } from "react-router-dom";
import { QueryClientProvider } from "@tanstack/react-query";
import { act, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { createTestQueryClient } from "@/test/test-utils";
import GRPCPage from "@/pages/GRPCPage";
import { grpcCampaign, grpcDetail, grpcFinding, grpcIDs, grpcRecording, grpcSchema } from "@/test/grpc-fixtures";
import type { GRPCKind } from "@/types/grpc";
import { grpcHistoryBackTo } from "@/hooks/grpcHistoryState";

const kinds: GRPCKind[] = ["recording", "campaign", "finding"];
const rows = { recording: grpcRecording, campaign: { ...grpcCampaign, status: "FINISHED" }, finding: grpcFinding };
const otherCampaign = "66666666-6666-4666-8666-666666666666";
const savedState = { owner: "history", selection: { tab: "saved" } };
let calls: { url: URL; method: string }[] = [];
let detailError = false;
const fetcher = vi.fn();
const reply = (value: unknown, status = 200) => new Response(JSON.stringify(value), { status });
const listCalls = (kind: GRPCKind) => calls.filter(({ url }) => url.pathname === `/api/v1/grpc/${kind}s`);
function show(path: string, state: unknown = null) {
    const client = createTestQueryClient();
    const entry: InitialEntry = {
        pathname: `/ui/grpc/${path.split(/[?#]/)[0]}`,
        search: path.includes("?") ? `?${path.split("?")[1]!.split("#")[0]}` : "",
        hash: path.includes("#") ? `#${path.split("#")[1]}` : "",
        state,
    };
    const router = createMemoryRouter([{ path: "/grpc/*", element: <GRPCPage /> }], {
        basename: "/ui",
        initialEntries: [entry],
    });
    render(
        <QueryClientProvider client={client}>
            <RouterProvider router={router} />
        </QueryClientProvider>,
    );
    return router;
}
async function currentPage(number: number) {
    await screen.findByRole("button", { name: `Page ${number}` });
    await waitFor(() => expect(screen.queryByText(/^Loading gRPC .*s…$/)).not.toBeInTheDocument());
}
const backLink = (kind: GRPCKind) => screen.findByRole("link", { name: `Back to gRPC ${kind}s` });

beforeEach(() => {
    calls = [];
    detailError = false;
    fetcher.mockReset().mockImplementation(async (raw: string, init?: RequestInit) => {
        const url = new URL(raw, "http://local.test");
        const method = init?.method ?? "GET";
        calls.push({ url, method });
        if (method !== "GET") throw new Error("Navigation must not start target work");
        if (url.pathname === `/api/v1/grpc/schemas/${grpcIDs.schema}`) return reply(grpcSchema);
        const match = url.pathname.match(/^\/api\/v1\/grpc\/(recording|campaign|finding)s(?:\/([^/]+))?(\/detail)?$/);
        if (!match) throw new Error(`Unexpected navigation read: ${raw}`);
        const kind = match[1] as GRPCKind;
        const row = rows[kind];
        if (match[3]) return reply({ ...grpcDetail, id: row.id, kind });
        if (match[2])
            return detailError
                ? reply({ error: "UNAVAILABLE", message: "Synthetic detail unavailable", request_id: "fixture" }, 503)
                : reply(row);
        if (url.searchParams.get("campaign_id") === "bad-campaign")
            return reply({ error: "INVALID_ID", message: "Invalid campaign filter", request_id: "fixture" }, 400);
        return reply({
            items: Array.from({ length: 20 }, (_, index) => ({
                ...row,
                id: index === 0 ? row.id : `aaaaaaaa-aaaa-4aaa-8aaa-${String(index).padStart(12, "0")}`,
            })),
            limit: 20,
            offset: Number(url.searchParams.get("offset")),
            redacted: true,
        });
    });
    vi.stubGlobal("fetch", fetcher);
});
afterEach(() => {
    expect(calls.every(({ method }) => method === "GET")).toBe(true);
    vi.unstubAllGlobals();
});

describe("gRPC history URL ownership", () => {
    it.each(kinds)("restores %s row context, unknown query values, fragment and state", async (kind) => {
        const search = `?offset=20&tag=a&tag=b${kind === "finding" ? `&campaign_id=${grpcIDs.campaign}` : ""}`;
        const router = show(`${kind}s${search}#saved-position`, savedState);
        await currentPage(2);
        fireEvent.click(await screen.findByRole("link", { name: rows[kind].id.slice(0, 8) }));
        const back = await backLink(kind);
        expect(back).toHaveAttribute("href", `/ui/grpc/${kind}s${search}#saved-position`);
        fireEvent.click(back);
        await currentPage(2);
        expect(router.state.location.search).toBe(search);
        expect(router.state.location.hash).toBe("#saved-position");
        expect(router.state.location.state).toEqual(savedState);
        expect(listCalls(kind).every(({ url }) => url.searchParams.get("offset") === "20")).toBe(true);
        if (kind === "finding")
            expect(screen.getByLabelText("Filter gRPC findings by campaign")).toHaveValue(grpcIDs.campaign);
    });

    it.each(kinds)("retains the same %s context through Open ID", async (kind) => {
        const search = `?offset=40&tag=a&tag=b${kind === "finding" ? `&campaign_id=${grpcIDs.campaign}` : ""}`;
        show(`${kind}s${search}`);
        await currentPage(3);
        fireEvent.change(screen.getByLabelText(`Open gRPC ${kind} ID`), { target: { value: rows[kind].id } });
        fireEvent.click(screen.getByRole("button", { name: `Open ${kind}` }));
        const back = await backLink(kind);
        expect(back).toHaveAttribute("href", `/ui/grpc/${kind}s${search}`);
        fireEvent.click(back);
        await currentPage(3);
    });

    it.each(kinds)("supports %s page changes and browser Back/Forward without extra effects", async (kind) => {
        const search = `?tag=a&tag=b&campaign_id=${grpcIDs.campaign}&campaign_id=${otherCampaign}`;
        const router = show(`${kind}s${search}`, savedState);
        await currentPage(1);
        fireEvent.click(screen.getByRole("button", { name: "Next" }));
        await currentPage(2);
        expect(new URLSearchParams(router.state.location.search).getAll("tag")).toEqual(["a", "b"]);
        expect(new URLSearchParams(router.state.location.search).getAll("campaign_id")).toEqual([
            grpcIDs.campaign,
            otherCampaign,
        ]);
        expect(router.state.location.state).toEqual(savedState);
        await act(async () => {
            await router.navigate(-1);
        });
        await currentPage(1);
        await act(async () => {
            await router.navigate(1);
        });
        await currentPage(2);
        const offsets = listCalls(kind).map(({ url }) => url.searchParams.get("offset"));
        expect(offsets).toEqual(["0", "20", "0", "20"]);
        if (kind !== "finding")
            expect(listCalls(kind).every(({ url }) => !url.searchParams.has("campaign_id"))).toBe(true);
    });

    it.each([
        "-20",
        "NaN",
        "Infinity",
        "1.5",
        "1e2",
        "1000001",
        "9007199254740992",
        "999999999999999999999999999999999999",
        "",
    ])("never sends an invalid saved offset: %s", async (offset) => {
        show(`recordings?offset=${offset}`);
        await currentPage(1);
        expect(listCalls("recording").map(({ url }) => url.searchParams.get("offset"))).toEqual(["0"]);
    });

    it.each(["20", "00020", "21", "1000000"])("keeps a bounded integer offset: %s", async (offset) => {
        const value = Number(offset);
        show(`recordings?offset=${offset}`);
        await currentPage(Math.floor(value / 20) + 1);
        expect(listCalls("recording")[0]!.url.searchParams.get("offset")).toBe(String(value));
        if (value === 1000000) expect(screen.getByRole("button", { name: "Next" })).toBeDisabled();
    });

    it("keeps an invalid campaign selection invalid instead of requesting all findings", async () => {
        show("findings?offset=20&campaign_id=bad-campaign");
        expect(await screen.findByRole("alert")).toHaveTextContent("Invalid campaign filter");
        expect(listCalls("finding")).toHaveLength(1);
        expect(listCalls("finding")[0]!.url.searchParams.get("campaign_id")).toBe("bad-campaign");
        expect(screen.getByLabelText("Filter gRPC findings by campaign")).toHaveValue("bad-campaign");
    });

    it("keeps the editable field through pagination and applies selection atomically", async () => {
        const router = show(`findings?offset=20&campaign_id=${grpcIDs.campaign}&tag=a&tag=b`, savedState);
        await currentPage(2);
        fireEvent.change(screen.getByLabelText("Filter gRPC findings by campaign"), {
            target: { value: otherCampaign },
        });
        expect(listCalls("finding")).toHaveLength(1);
        fireEvent.click(screen.getByRole("button", { name: "Next" }));
        await currentPage(3);
        expect(screen.getByLabelText("Filter gRPC findings by campaign")).toHaveValue(otherCampaign);
        expect(listCalls("finding")[1]!.url.searchParams.get("campaign_id")).toBe(grpcIDs.campaign);
        const before = listCalls("finding").length;
        fireEvent.click(screen.getByRole("button", { name: "Apply campaign filter" }));
        await currentPage(1);
        expect(
            listCalls("finding")
                .slice(before)
                .map(({ url }) => [url.searchParams.get("offset"), url.searchParams.get("campaign_id")]),
        ).toEqual([["0", otherCampaign]]);
        const params = new URLSearchParams(router.state.location.search);
        expect(params.has("offset")).toBe(false);
        expect(params.getAll("tag")).toEqual(["a", "b"]);
        expect(router.state.location.state).toEqual(savedState);
    });

    it("clears only the applied campaign filter and page", async () => {
        const router = show(`findings?offset=40&campaign_id=${grpcIDs.campaign}&tag=a&tag=b`, savedState);
        await currentPage(3);
        fireEvent.change(screen.getByLabelText("Filter gRPC findings by campaign"), { target: { value: "" } });
        fireEvent.click(screen.getByRole("button", { name: "Apply campaign filter" }));
        await currentPage(1);
        expect(router.state.location.search).toBe("?tag=a&tag=b");
        expect(router.state.location.state).toEqual(savedState);
        expect(
            listCalls("finding").map(({ url }) => [
                url.searchParams.get("offset"),
                url.searchParams.get("campaign_id"),
            ]),
        ).toEqual([
            ["40", grpcIDs.campaign],
            ["0", null],
        ]);
    });

    it("changes runtime kind without treating a campaign query as a recording filter", async () => {
        const router = show(`findings?offset=20&campaign_id=${grpcIDs.campaign}`);
        await currentPage(2);
        fireEvent.change(screen.getByLabelText("Filter gRPC findings by campaign"), {
            target: { value: otherCampaign },
        });
        await act(async () => {
            await router.navigate(`/grpc/recordings?offset=40&campaign_id=${grpcIDs.campaign}`);
        });
        await currentPage(3);
        expect(
            listCalls("recording").map(({ url }) => [
                url.searchParams.get("offset"),
                url.searchParams.get("campaign_id"),
            ]),
        ).toEqual([["40", null]]);
        await act(async () => {
            await router.navigate(-1);
        });
        await currentPage(2);
        expect(screen.getByLabelText("Filter gRPC findings by campaign")).toHaveValue(grpcIDs.campaign);
        expect(listCalls("finding").every(({ url }) => url.searchParams.get("campaign_id") === grpcIDs.campaign)).toBe(
            true,
        );
    });

    it("does not import HTTP filters into any native request", async () => {
        const router = show("recordings?offset=20&severity=HIGH&review_label=true_positive&status=CONFIRMED");
        await currentPage(2);
        for (const kind of kinds) {
            if (kind !== "recording")
                await act(async () => {
                    await router.navigate(
                        `/grpc/${kind}s?offset=20&severity=HIGH&review_label=true_positive&status=CONFIRMED`,
                    );
                });
            await currentPage(2);
            expect([...listCalls(kind)[0]!.url.searchParams.keys()].sort()).toEqual(["limit", "offset"]);
        }
    });
});

describe("gRPC card return authority", () => {
    it.each(kinds)("uses a safe public %s fallback for a direct link and an arbitrary from", async (kind) => {
        show(`${kind}s/${rows[kind].id}?from=https://outside.test/`, { from: "https://outside.test/" });
        expect(await backLink(kind)).toHaveAttribute("href", `/ui/grpc/${kind}s`);
    });

    it.each(kinds)("restores %s list context when its card cannot load", async (kind) => {
        const router = show(`${kind}s?offset=20&tag=a&tag=b`, savedState);
        await currentPage(2);
        detailError = true;
        fireEvent.click(await screen.findByRole("link", { name: rows[kind].id.slice(0, 8) }));
        expect(await screen.findByRole("alert")).toHaveTextContent("Synthetic detail unavailable");
        const back = await backLink(kind);
        expect(back).toHaveAttribute("href", `/ui/grpc/${kind}s?offset=20&tag=a&tag=b`);
        fireEvent.click(back);
        await currentPage(2);
        expect(router.state.location.state).toEqual(savedState);
    });

    it.each([
        null,
        {},
        { from: "/grpc/findings?offset=20" },
        { grpcHistory: "https://outside.test/" },
        { grpcHistory: { kind: "recording", search: "?offset=20", hash: "" } },
        { grpcHistory: { kind: "finding", search: "https://outside.test/", hash: "" } },
        { grpcHistory: { kind: "finding", search: "//outside.test/", hash: "" } },
        { grpcHistory: { kind: "finding", search: "?offset=20#bad", hash: "" } },
        { grpcHistory: { kind: "finding", search: "?offset=20", hash: "outside" } },
        { grpcHistory: { kind: "finding", search: 20, hash: "" } },
    ])("rejects an unknown or malformed source: %j", (state) => {
        expect(grpcHistoryBackTo("finding", state)).toEqual({ to: { pathname: "/grpc/findings" }, state: null });
    });

    it("keeps its list source through message inspection and another resource pane", async () => {
        const router = show("recordings?offset=20&tag=a&tag=b", savedState);
        await currentPage(2);
        fireEvent.click(await screen.findByRole("link", { name: grpcIDs.recording.slice(0, 8) }));
        const source = router.state.location.state;
        fireEvent.click(await screen.findByRole("button", { name: "Open message details" }));
        await screen.findByText("Values redacted");
        expect(router.state.location.state).toEqual(source);
        fireEvent.click(screen.getByRole("link", { name: grpcIDs.schema }));
        await screen.findByRole("heading", { name: /gRPC schema/ });
        await act(async () => {
            await router.navigate(-1);
        });
        expect(await backLink("recording")).toHaveAttribute("href", "/ui/grpc/recordings?offset=20&tag=a&tag=b");
        expect(router.state.location.state).toEqual(source);
        fireEvent.click(await backLink("recording"));
        await currentPage(2);
        expect(router.state.location.state).toEqual(savedState);
    });
});
