import { beforeEach, afterEach, describe, expect, it, vi } from "vitest";
import { Route, Routes } from "react-router-dom";
import { fireEvent, render, screen, waitFor, within } from "@/test/test-utils";
import RecordingDetailPage from "@/pages/RecordingDetailPage";
import { recordingFixture } from "@/test/api-fixtures";
import { CampaignRecordingFields } from "@/components/CampaignFields";
import type { RecordingKind, RecordingSession } from "@/types/api";

const fetcher = vi.fn();
let kind: RecordingKind;
let fail: boolean;
const response = (data: unknown, status = 200) => new Response(JSON.stringify(data), { status });
const session = (): RecordingSession => ({ ...recordingFixture, kind, source: "legacy", entry_count: 1 });
const patches = () => fetcher.mock.calls.filter(([, init]) => init.method === "PATCH");
beforeEach(() => {
    kind = "unclassified"; fail = false;
    fetcher.mockReset().mockImplementation(async (url: string, init: RequestInit) => {
        if (new URL(url, "https://local.test").pathname.endsWith("/entries")) return response({ recording_id: recordingFixture.id, items: session().entries, offset: 0, max_body_bytes: 65_536 });
        if (init.method === "PATCH") {
            if (fail) return response({ error: "INVALID_RECORDING_KIND", message: "Purpose could not be saved", request_id: "kind-error" }, 400);
            kind = JSON.parse(String(init.body)).kind;
            return response({ ...session(), entries: undefined });
        }
        return response({ ...session(), entries: undefined });
    }); vi.stubGlobal("fetch", fetcher);
});
afterEach(() => vi.unstubAllGlobals());
const show = () => render(<Routes><Route path="/recordings/:id" element={<RecordingDetailPage />} /></Routes>, { initialEntries: [`/ui/recordings/${recordingFixture.id}`] });

describe("recording purpose interface", () => {
    it("keeps a legacy record unclassified regardless of its one visible request", async () => {
        show();
        const purpose = await screen.findByRole("region", { name: "Recording purpose" });
        expect(within(purpose).getByRole("alert")).toHaveTextContent("explicit purpose");
        expect(purpose).toHaveTextContent("Source: Legacy");
        for (const radio of within(purpose).getAllByRole("radio")) expect(radio).not.toBeChecked();
        expect(within(purpose).getByRole("button", { name: "Save purpose" })).toBeDisabled();
        expect(patches()).toHaveLength(0);
    });
    it.each(["Independent examples", "Scenario"])("saves %s only after explicit confirmation and keeps the request visible", async label => {
        show(); const purpose = await screen.findByRole("region", { name: "Recording purpose" });
        const radio = within(purpose).getByRole("radio", { name: new RegExp(`^${label}`) });
        fireEvent.click(radio); expect(patches()).toHaveLength(0);
        fireEvent.click(within(purpose).getByRole("button", { name: "Save purpose" }));
        await within(purpose).findByText("Recording purpose saved.");
        expect(patches()).toHaveLength(1);
        expect(JSON.parse(patches()[0]![1].body)).toEqual({ kind: label === "Scenario" ? "scenario" : "independent" });
        expect(purpose).toHaveTextContent("Source: Legacy");
        expect(screen.getByText("GET", { selector: ".badge" })).toBeInTheDocument();
        expect(within(purpose).getByRole("button", { name: "Save purpose" })).toBeDisabled();
    });
    it("keeps the choice and requests after rejection until the user explicitly retries", async () => {
        fail = true; show(); const purpose = await screen.findByRole("region", { name: "Recording purpose" });
        fireEvent.click(within(purpose).getByRole("radio", { name: /^Scenario/ }));
        fireEvent.click(within(purpose).getByRole("button", { name: "Save purpose" }));
        await within(purpose).findByText(/Purpose could not be saved/);
        expect(within(purpose).getByRole("radio", { name: /^Scenario/ })).toBeChecked();
        expect(patches()).toHaveLength(1); expect(kind).toBe("unclassified");
        expect(screen.getByText("GET", { selector: ".badge" })).toBeInTheDocument();
        fail = false; fireEvent.click(within(purpose).getByRole("button", { name: "Save purpose" }));
        await waitFor(() => expect(kind).toBe("scenario")); expect(patches()).toHaveLength(2);
    });
    it("labels purposes and provenance in seed choices and links to explicit classification", () => {
        const refresh = vi.fn();
        render(<CampaignRecordingFields recordings={[session(), { ...session(), id: "other", kind: "independent", source: "har" }]} name="Campaign" onNameChange={vi.fn()} recordingIDs={[recordingFixture.id]} onToggle={vi.fn()} onRetryRecordings={refresh} />, { initialEntries: ["/ui"] });
        expect(screen.getByText("Choose purpose", { selector: ".badge" })).toBeInTheDocument();
        expect(screen.getByText("Independent examples", { selector: ".badge" })).toBeInTheDocument();
        expect(screen.getByText("HAR import")).toBeInTheDocument();
        expect(screen.getByRole("link", { name: "Choose purpose in a new tab" })).toHaveAttribute("href", `/ui/recordings/${recordingFixture.id}`);
        expect(screen.getByRole("alert")).toHaveTextContent("1 selected recording(s) need a purpose");
        fireEvent.click(screen.getByRole("button", { name: "Refresh recording purposes" })); expect(refresh).toHaveBeenCalledOnce();
        expect(patches()).toHaveLength(0);
    });
    it("keeps a review link for selected seeds beyond the loaded page", () => {
        render(<CampaignRecordingFields recordings={[]} name="Campaign" onNameChange={vi.fn()} recordingIDs={["unloaded-id"]} onToggle={vi.fn()} />, { initialEntries: ["/ui"] });
        expect(screen.getByRole("link", { name: "unloaded-id — review purpose" })).toHaveAttribute("href", "/ui/recordings/unloaded-id");
    });
});
