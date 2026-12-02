import { setAPIToken } from "@/api/access";
import { beforeEach, afterEach, describe, expect, it, vi } from "vitest";
import { Routes, Route, useParams } from "react-router-dom";
import { render, screen, fireEvent, waitFor } from "@/test/test-utils";
import CampaignCreatePage from "@/pages/CampaignCreatePage";
import type { CampaignConfig, CreateCampaignRequest, RecordingSession } from "@/types/api";
import { campaignFixture } from "@/test/api-fixtures";
import { campaignCommandFixture, campaignCommandResponse } from "@/test/campaign-command-fixtures";
import { creationFixture, createdCampaignId } from "@/test/campaign-creation-fixtures";

const fetchMock = vi.fn();
const seed = (number: number): RecordingSession => ({ id: `seed-${String(number).padStart(3, "0")}`, schema_version: 1, created_at: "2026-10-16T00:00:00Z", kind: legacy && number === 1 ? "unclassified" : "independent", source: legacy && number === 1 ? "legacy" : "proxy", target: { scheme: "https", host: number === 2 ? "second.example" : "example.test", port: 443, path: "/api" }, entry_count: 1 });
let legacy = false;
let paginated = false;
let recordingsFail = false;
let empty = false;
let validationFail = false;
let createFail = false;
let startFail = false;
let normalize: (config: CampaignConfig) => CampaignConfig;
let created: CreateCampaignRequest[];
let started: string[];
let validated: CampaignConfig[];
const response = (value: unknown, status = 200) => ({ ok: status < 400, status, json: async () => value });

function Destination() { return <h1>Campaign destination {useParams().id}</h1>; }
function show() {
    return render(<Routes><Route path="campaigns/new" element={<CampaignCreatePage />} /><Route path="campaigns/:id" element={<Destination />} /></Routes>, { initialEntries: ["/ui/campaigns/new"] });
}
async function begin() {
    await screen.findByRole("textbox", { name: "Campaign name" });
    fireEvent.change(screen.getByRole("textbox", { name: "Campaign name" }), { target: { value: "Wizard campaign" } });
    fireEvent.click(await screen.findByRole("checkbox", { name: /seed-001/ }));
}
function next() { fireEvent.click(screen.getByRole("button", { name: "Next" })); }
async function review() {
    await begin(); next(); next();
    await screen.findByLabelText("Schema-aware boundaries");
    next(); next();
    fireEvent.click(screen.getByRole("button", { name: "Review configuration" }));
    await screen.findByRole("region", { name: "Validated campaign review" });
}

beforeEach(() => {
    legacy = false; paginated = false; recordingsFail = false; empty = false; validationFail = false; createFail = false; startFail = false;
    normalize = config => config; created = []; started = []; validated = [];
    fetchMock.mockReset().mockImplementation(async (url: string, init: RequestInit = {}) => {
        if (url === "/api/v1/llm/backends") return response({ backends: [] });
        if (url.includes("/recordings?")) {
            if (recordingsFail) return response({ error: "LIST_FAILED", message: "recordings unavailable", request_id: "recordings-request" }, 503);
            return response(empty ? [] : paginated ? url.includes("offset=50") ? [seed(51)] : Array.from({ length: 50 }, (_, index) => seed(index + 1)) : [seed(1), seed(2)]);
        }
        if (url.includes("/catalog/")) return response({ categories: [{ id: "schema", label: "Schema-aware boundaries", enabled_field: "schema_aware", operators: [], default_operators: [] }] });
        if (url.endsWith("/validate")) {
            const config = JSON.parse(String(init.body)) as CampaignConfig; validated.push(config);
            return validationFail ? response({ error: "INVALID_CONFIG", message: "invalid grammar", request_id: "validation-request" }, 422) : response(normalize(config));
        }
        if (url === "/api/v1/campaigns" && init.method === "POST") {
            created.push(JSON.parse(String(init.body)) as CreateCampaignRequest);
            return createFail ? response({ error: "CREATE_FAILED", message: "could not save campaign", request_id: "create-request" }, 500) : campaignCommandResponse(creationFixture);
        }
        if (url === `/api/v1/campaigns/${createdCampaignId}`) return response({ ...campaignFixture, id: createdCampaignId, status: "CREATED", name: "Wizard campaign" });
        if (url.endsWith("/start")) {
            started.push(url);
            return startFail ? response({ error: "RESOURCE_LIMIT", message: "concurrent campaign limit reached", request_id: "start-request" }, 429) : campaignCommandResponse(campaignCommandFixture);
        }
        throw new Error(`Unexpected request: ${url}`);
    });
    vi.stubGlobal("fetch", fetchMock);
});
afterEach(() => vi.unstubAllGlobals());

describe("Campaign creation wizard", () => {
    // Empty raw delimiters are invalid too; validation never rewrites the entered URL.
    it.each(["#", "?", "?q=1", "#section", "?q=1#section"])("rejects the target suffix %j before server validation", async suffix => {
        show(); await begin(); next();
        const target = `https://example.test/prefix${suffix}`;
        fireEvent.change(screen.getByLabelText("Target base URL"), { target: { value: target } }); next();
        expect(screen.getByRole("heading", { name: "Step 2 of 6: Target and limits" })).toBeInTheDocument();
        expect(screen.getByRole("alert")).toHaveTextContent("without credentials, a query or a fragment");
        expect(screen.getByLabelText("Target base URL")).toHaveValue(target);
        expect(validated).toHaveLength(0); expect(created).toHaveLength(0); expect(started).toHaveLength(0);
    });
    it.each(["https://example.test:443/raw/%23", "https://example.test/raw/%3F", "https://example.test/a//b/%2f/%23/%3F"])("preserves the raw escaped target %s through validation and creation", async target => {
        show(); await begin(); next();
        fireEvent.change(screen.getByLabelText("Target base URL"), { target: { value: target } }); next();
        await screen.findByLabelText("Schema-aware boundaries"); next(); next();
        fireEvent.click(screen.getByRole("button", { name: "Review configuration" }));
        await screen.findByRole("region", { name: "Validated campaign review" });
        expect(validated[0]?.target.base_url).toBe(target); expect(created).toHaveLength(0);
        fireEvent.click(screen.getByRole("button", { name: "Create Campaign" }));
        await waitFor(() => expect(created).toHaveLength(1));
        expect(created[0]?.config.target.base_url).toBe(target); expect(started).toHaveLength(0);
    });
    it("waits for creation completion before an explicitly requested Start", async () => {
        const original = fetchMock.getMockImplementation()!; let ready = false;
        fetchMock.mockImplementation(async (url: string, init: RequestInit = {}) => {
            if (url === "/api/v1/campaigns" && init.method === "POST") {
                await original(url, init); return campaignCommandResponse({ ...creationFixture, status: "QUEUED" });
            }
            if (url === `/api/v1/operations/${creationFixture.id}`) return ready ? response(creationFixture)
                : response({ error: "UNAVAILABLE", message: "private diagnostics", request_id: "creation-read" }, 503);
            return original(url, init);
        });
        show(); await review(); fireEvent.click(screen.getByRole("button", { name: "Create and Start" }));
        const retry = await screen.findByRole("button", { name: "Continue checking creation" });
        expect(started).toHaveLength(0); expect(screen.queryByRole("heading", { name: /Campaign destination/ })).not.toBeInTheDocument();
        expect(fetchMock.mock.calls.some(([url]) => url === `/api/v1/campaigns/${createdCampaignId}`)).toBe(false);
        ready = true; fireEvent.click(retry);
        await screen.findByRole("heading", { name: `Campaign destination ${createdCampaignId}` });
        expect(created).toHaveLength(1); expect(started).toEqual([`/api/v1/campaigns/${createdCampaignId}/start`]);
    });

    it("keeps the reviewed body and key after a lost receipt and retries without starting", async () => {
        const original = fetchMock.getMockImplementation()!;
        let lost = true;
        fetchMock.mockImplementation(async (url: string, init: RequestInit = {}) => {
            if (url === "/api/v1/campaigns" && init.method === "POST" && lost) throw new TypeError("private network details");
            return original(url, init);
        });
        show(); await review(); fireEvent.click(screen.getByRole("button", { name: "Create Campaign" }));
        const retry = await screen.findByRole("button", { name: "Retry same creation attempt" });
        expect(screen.getByRole("button", { name: "Back" })).toBeDisabled();
        expect(screen.getByRole("button", { name: "Create Campaign" })).toBeDisabled();
        expect(screen.queryByText(/private network/)).not.toBeInTheDocument();
        const writes = () => fetchMock.mock.calls.filter(([url, init]) => url === "/api/v1/campaigns" && init.method === "POST");
        const first = writes()[0]![1]; lost = false; fireEvent.click(retry);
        await screen.findByRole("heading", { name: `Campaign destination ${createdCampaignId}` });
        expect(writes()).toHaveLength(2); expect(writes()[1]![1].body).toBe(first.body); expect(writes()[1]![1].headers).toEqual(first.headers);
        expect(started).toHaveLength(0);
    });

    it("unlocks the saved review only through an explicit new attempt", async () => {
        createFail = true; show(); await review(); fireEvent.click(screen.getByRole("button", { name: "Create Campaign" }));
        await screen.findByRole("button", { name: "Retry same creation attempt" });
        expect(screen.getByRole("button", { name: "Back" })).toBeDisabled();
        fireEvent.click(screen.getByRole("button", { name: "Edit as a new attempt" }));
        await waitFor(() => expect(screen.getByRole("button", { name: "Back" })).toBeEnabled());
        expect(screen.getByRole("button", { name: "Create Campaign" })).toBeEnabled();
        expect(created).toHaveLength(1);
    });

    it("allows saving a campaign with an unclassified seed while requiring a purpose before Start", async () => {
        legacy = true; show(); await review();
        expect(screen.getByRole("button", { name: "Create and Start" })).toBeDisabled();
        expect(screen.getByRole("button", { name: "Create Campaign" })).toBeEnabled();
        const reviewed = screen.getByRole("list", { name: "Reviewed recordings" });
        expect(reviewed).toHaveTextContent("Choose purpose");
        fireEvent.click(screen.getByRole("button", { name: "Create Campaign" }));
        await screen.findByRole("heading", { name: `Campaign destination ${createdCampaignId}` });
        expect(created).toHaveLength(1); expect(started).toHaveLength(0);
    });
    it("refreshes a purpose chosen in another tab before an explicit Create and Start", async () => {
        legacy = true; show(); await review();
        expect(screen.getByRole("button", { name: "Create and Start" })).toBeDisabled();
        legacy = false; fireEvent.click(screen.getAllByRole("button", { name: "Refresh recording purposes", hidden: false })[0]!);
        await waitFor(() => expect(screen.getByRole("button", { name: "Create and Start" })).toBeEnabled());
        expect(created).toHaveLength(0); expect(started).toHaveLength(0);
        fireEvent.click(screen.getByRole("button", { name: "Create and Start" }));
        await screen.findByRole("heading", { name: `Campaign destination ${createdCampaignId}` });
        expect(created).toHaveLength(1); expect(started).toHaveLength(1);
    });
    it("requires a name and recording on the first step and never submits with Enter", async () => {
        show();
        await screen.findByRole("textbox", { name: "Campaign name" });
        next(); expect(screen.getByRole("alert")).toHaveTextContent("Enter a campaign name");
        fireEvent.change(screen.getByLabelText("Campaign name"), { target: { value: "Test" } });
        next(); expect(screen.getByRole("alert")).toHaveTextContent("Select at least one recording");
        fireEvent.click(screen.getByRole("checkbox", { name: /seed-001/ }));
        fireEvent.keyDown(screen.getByLabelText("Campaign name"), { key: "Enter" });
        fireEvent.submit(screen.getByLabelText("Campaign name").closest("form")!);
        expect(created).toHaveLength(0); expect(validated).toHaveLength(0);
        expect(screen.queryByRole("button", { name: "Create Campaign" })).not.toBeInTheDocument();
        next(); expect(screen.getByLabelText("Workers")).toHaveValue(8); expect(screen.getByLabelText("RPS")).toHaveValue(50);
        expect(screen.getByLabelText("Target base URL")).toHaveValue("https://example.test:443");
    });

    it("keeps fields and invalid dictionary drafts across Back/Next without overwriting a manual target", async () => {
        show(); await begin(); next();
        fireEvent.change(screen.getByLabelText("Target base URL"), { target: { value: "https://manual.example/v1" } });
        fireEvent.change(screen.getByLabelText("Workers"), { target: { value: "3" } }); next();
        fireEvent.click(await screen.findByLabelText("Schema-aware boundaries"));
        fireEvent.change(screen.getByLabelText("Header dictionary JSON"), { target: { value: "invalid dictionary" } });
        next(); expect(screen.getByRole("heading", { name: "Step 3 of 6: Mutations" })).toBeInTheDocument();
        fireEvent.click(screen.getByRole("button", { name: "Back" }));
        fireEvent.click(screen.getByRole("button", { name: "Back" }));
        fireEvent.click(screen.getByRole("checkbox", { name: /seed-001/ })); fireEvent.click(screen.getByRole("checkbox", { name: /seed-002/ }));
        next(); expect(screen.getByLabelText("Target base URL")).toHaveValue("https://manual.example/v1");
        expect(screen.getByLabelText("Workers")).toHaveValue(3); next();
        expect(screen.getByLabelText("Schema-aware boundaries")).toBeChecked();
        expect(screen.getByLabelText("Header dictionary JSON")).toHaveValue("invalid dictionary");
        fireEvent.change(screen.getByLabelText("Header dictionary JSON"), { target: { value: "{}" } }); next();
        fireEvent.change(screen.getByLabelText("Regex Patterns (one per line)"), { target: { value: "first\n\nsecond\n" } }); next();
        fireEvent.change(screen.getByLabelText("Confirmation Runs"), { target: { value: "5" } });
        fireEvent.click(screen.getByRole("button", { name: "Back" }));
        expect(screen.getByLabelText("Regex Patterns (one per line)")).toHaveValue("first\n\nsecond\n"); next();
        expect(screen.getByLabelText("Confirmation Runs")).toHaveValue(5);
        fireEvent.click(screen.getByRole("button", { name: "Review configuration" }));
        await screen.findByRole("region", { name: "Validated campaign review" });
        expect(validated[0]!.anomaly.regex_patterns).toEqual(["first", "second"]);
    });

    it("revisits validated sections without losing selections and revalidates an edited review", async () => {
        show(); await review();
        expect(validated).toHaveLength(1);
        fireEvent.click(screen.getByRole("button", { name: "Edit target and limits" }));
        expect(screen.queryByRole("region", { name: "Validated campaign review" })).toBeNull();
        fireEvent.change(screen.getByLabelText("RPS"), { target: { value: "11" } });
        fireEvent.click(screen.getByRole("button", { name: "Go to Review step" }));
        await screen.findByRole("region", { name: "Validated campaign review" });
        expect(validated).toHaveLength(2);
        expect(validated[1]!.limits.rps).toBe(11);
        fireEvent.click(screen.getByRole("button", { name: "Edit recordings" }));
        expect(screen.getByRole("checkbox", { name: /seed-001/ })).toBeChecked();
        fireEvent.change(screen.getByLabelText("Campaign name"), { target: { value: "" } });
        fireEvent.click(screen.getByRole("button", { name: "Go to Review step" }));
        expect(screen.getByRole("alert")).toHaveTextContent("Enter a campaign name");
        expect(validated).toHaveLength(2);
        expect(screen.queryByRole("button", { name: "Create Campaign" })).toBeNull();
        fireEvent.change(screen.getByLabelText("Campaign name"), { target: { value: "Updated campaign" } });
        fireEvent.click(screen.getByRole("button", { name: "Go to Review step" }));
        await screen.findByRole("region", { name: "Validated campaign review" });
        fireEvent.click(screen.getByRole("button", { name: "Create Campaign" }));
        await screen.findByText(`Campaign destination ${createdCampaignId}`);
        expect(created[0]!.name).toBe("Updated campaign");
        expect(created[0]!.config.limits.rps).toBe(11);
        expect(created[0]!.recording_ids).toEqual(["seed-001"]);
    });

    it("discards the former review when direct navigation revalidates a rejected changed draft", async () => {
        show(); await review();
        fireEvent.click(screen.getByRole("button", { name: "Edit target and limits" }));
        fireEvent.change(screen.getByLabelText("RPS"), { target: { value: "0" } });
        fireEvent.click(screen.getByRole("button", { name: "Go to Recordings step" }));
        validationFail = true;
        fireEvent.click(screen.getByRole("button", { name: "Go to Review step" }));
        await waitFor(() => expect(screen.getByRole("alert")).toHaveTextContent("INVALID_CONFIG"));
        expect(validated).toHaveLength(2);
        expect(validated[1]!.limits.rps).toBe(0);
        expect(screen.queryByRole("region", { name: "Validated campaign review" })).toBeNull();
        expect(screen.queryByRole("button", { name: "Create Campaign" })).toBeNull();
        expect(created).toHaveLength(0);
    });

    it("does not allow the step navigation to skip unvisited or invalid setup stages", async () => {
        show(); await screen.findByLabelText("Campaign name");
        expect(screen.getByRole("button", { name: "Go to Review step" })).toBeDisabled();
        await begin(); next(); next();
        await screen.findByRole("heading", { name: "Step 3 of 6: Mutations" });
        fireEvent.click(screen.getByRole("button", { name: "Go to Recordings step" }));
        fireEvent.change(screen.getByLabelText("Campaign name"), { target: { value: "" } });
        fireEvent.click(screen.getByRole("button", { name: "Go to Mutations step" }));
        expect(screen.getByRole("alert")).toHaveTextContent("Enter a campaign name");
        expect(screen.getByRole("heading", { name: "Step 1 of 6: Recordings" })).toBeInTheDocument();
        expect(validated).toHaveLength(0); expect(created).toHaveLength(0);
    });

    it("checks target limits on their step", async () => {
        show(); await begin(); next();
        fireEvent.change(screen.getByLabelText("Target base URL"), { target: { value: "file:///tmp/input" } }); next();
        expect(screen.getByRole("alert")).toHaveTextContent("HTTP or HTTPS");
        fireEvent.change(screen.getByLabelText("Target base URL"), { target: { value: "https://example.test" } });
        fireEvent.change(screen.getByLabelText("Max Tests (0=unlimited)"), { target: { value: "0" } }); next();
        expect(screen.getByRole("alert")).toHaveTextContent("positive test limit or duration");
        expect(created).toHaveLength(0); expect(validated).toHaveLength(0);
    });

    it("preserves recordings selected across paginated choices", async () => {
        paginated = true; show(); await begin();
        fireEvent.click(screen.getByRole("button", { name: "Load more recordings" }));
        fireEvent.click(await screen.findByRole("checkbox", { name: /seed-051/ }));
        expect(screen.getByRole("checkbox", { name: /seed-001/ })).toBeChecked();
        next(); next(); await screen.findByLabelText("Schema-aware boundaries"); next(); next();
        fireEvent.click(screen.getByRole("button", { name: "Review configuration" }));
        expect(await screen.findByRole("list", { name: "Reviewed recordings" })).toHaveTextContent("seed-051");
        fireEvent.click(screen.getByRole("button", { name: "Create Campaign" }));
        await screen.findByText(`Campaign destination ${createdCampaignId}`);
        expect(created[0]!.recording_ids).toEqual(["seed-001", "seed-051"]);
    });

    it("renders and submits the normalized server configuration while hiding secrets", async () => {
        normalize = config => ({ ...config, limits: { ...config.limits, rps: 17, endpoint_weights: [{ method: "GET", path: "/items/:id", weight: 2 }] }, mutations: { ...config.mutations, auth_hmac_key: "private-hmac", auth_confusion_key: "private-key", header_dictionary: { Authorization: ["private-header"] } } });
        show(); await review();
        const preview = screen.getByLabelText("Validated campaign configuration");
        expect(preview).toHaveTextContent('"rps": 17'); expect(preview).toHaveTextContent('"method": "GET"'); expect(preview).toHaveTextContent("/items/:id");
        expect(preview).not.toHaveTextContent("private-hmac"); expect(preview).not.toHaveTextContent("private-key"); expect(preview).not.toHaveTextContent("private-header");
        expect(localStorage.length).toBe(0);
        fireEvent.submit(preview.closest("form")!); expect(created).toHaveLength(0);
        fireEvent.click(screen.getByRole("button", { name: "Create Campaign" }));
        await screen.findByText(`Campaign destination ${createdCampaignId}`);
        expect(created).toHaveLength(1); expect(started).toHaveLength(0);
        expect(created[0]!.config).toEqual(normalize(validated[0]!));
        expect(created[0]!.config.mutations.auth_hmac_key).toBe("private-hmac");
    });

    it("shows validation errors and allows correction before any creation", async () => {
        validationFail = true; show(); await begin(); next(); next(); await screen.findByLabelText("Schema-aware boundaries"); next(); next();
        fireEvent.click(screen.getByRole("button", { name: "Review configuration" }));
        await waitFor(() => expect(screen.getByRole("alert")).toHaveTextContent("validation-request"));
        expect(screen.getByRole("alert")).toHaveTextContent("INVALID_CONFIG"); expect(created).toHaveLength(0);
        expect(screen.getByRole("heading", { name: "Step 5 of 6: Triage" })).toBeInTheDocument();
        validationFail = false; fireEvent.click(screen.getByRole("button", { name: "Review configuration" }));
        await screen.findByRole("region", { name: "Validated campaign review" });
        expect(created).toHaveLength(0);
    });

    it("creates and starts only once despite repeated clicks", async () => {
        show(); await review();
        const button = screen.getByRole("button", { name: "Create and Start" }); fireEvent.click(button); fireEvent.click(button);
        await screen.findByText(`Campaign destination ${createdCampaignId}`);
        expect(created).toHaveLength(1); expect(started).toEqual([`/api/v1/campaigns/${createdCampaignId}/start`]);
    });

    it("retries start with the acknowledged ID after RESOURCE_LIMIT without creating another campaign", async () => {
        startFail = true; show(); await review(); fireEvent.click(screen.getByRole("button", { name: "Create and Start" }));
        await waitFor(() => expect(screen.getByRole("alert")).toHaveTextContent("RESOURCE_LIMIT"));
        expect(screen.getByRole("alert")).toHaveTextContent("start-request");
        expect(screen.getByRole("button", { name: "Back" })).toBeDisabled();
        expect(screen.queryByRole("button", { name: "Create Campaign" })).not.toBeInTheDocument();
        expect(screen.getByRole("link", { name: createdCampaignId })).toHaveAttribute("href", `/ui/campaigns/${createdCampaignId}`);
        startFail = false; const retry = screen.getByRole("button", { name: "Retry Start" }); fireEvent.click(retry); fireEvent.click(retry);
        await screen.findByText(`Campaign destination ${createdCampaignId}`);
        expect(created).toHaveLength(1); expect(started).toEqual([`/api/v1/campaigns/${createdCampaignId}/start`, `/api/v1/campaigns/${createdCampaignId}/start`]);
    });

    it("retains review after creation failure and reports the request ID", async () => {
        createFail = true; show(); await review(); fireEvent.click(screen.getByRole("button", { name: "Create Campaign" }));
        await waitFor(() => expect(screen.getByRole("alert")).toHaveTextContent("create-request"));
        expect(screen.getByRole("region", { name: "Validated campaign review" })).toBeInTheDocument();
        expect(started).toHaveLength(0);
    });

    it("shows empty state and retries recording errors", async () => {
        empty = true; const view = show();
        await screen.findByRole("link", { name: "Import recordings" });
        expect(screen.getByText(/No recordings available/)).toBeInTheDocument(); view.unmount();
        empty = false; recordingsFail = true; show();
        await waitFor(() => expect(screen.getByRole("alert")).toHaveTextContent("recordings-request"));
        recordingsFail = false; fireEvent.click(screen.getByRole("button", { name: "Retry recordings" }));
        await screen.findByRole("checkbox", { name: /seed-001/ });
    });
});

// A reviewed draft belongs to the same API access context as its validation.
it("requires fresh validation after access changes while preserving the draft", async () => {
    show(); await review();
    setAPIToken("replacement-access");
    fireEvent.click(screen.getByRole("button", { name: /^Create Campaign$/ }));
    expect(await screen.findByRole("alert")).toHaveTextContent("API access changed");
    expect(screen.getByRole("heading", { name: "Step 5 of 6: Triage" })).toBeInTheDocument();
    expect(created).toHaveLength(0);
    fireEvent.click(screen.getByRole("button", { name: "Review configuration" }));
    await screen.findByRole("region", { name: "Validated campaign review" });
    expect(screen.getByRole("region", { name: "Validated campaign review" })).toHaveTextContent("Wizard campaign");
    setAPIToken("");
});

it("aborts draft validation when leaving campaign creation", async () => {
    let signal: AbortSignal | null = null;
    const original = fetchMock.getMockImplementation()!;
    fetchMock.mockImplementation((url: string, init: RequestInit = {}) => {
        if (url.endsWith("/validate")) {
            signal = init.signal as AbortSignal;
            return new Promise((_resolve, reject) => signal!.addEventListener("abort", () => reject(new DOMException("Aborted", "AbortError"))));
        }
        return original(url, init);
    });
    const view = show();
    await begin(); next(); next();
    await screen.findByLabelText("Schema-aware boundaries");
    next(); next();
    fireEvent.click(screen.getByRole("button", { name: "Review configuration" }));
    await waitFor(() => expect(signal).not.toBeNull());
    view.unmount();
    expect(signal!.aborted).toBe(true);
    expect(created).toHaveLength(0);
});
