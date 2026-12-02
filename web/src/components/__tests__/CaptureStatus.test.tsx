import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { render, screen, fireEvent, waitFor, within, act } from "@/test/test-utils";
import { QueryClientProvider } from "@tanstack/react-query";
import { CaptureStatus } from "@/components/CaptureStatus";
import RecordingsPage from "@/pages/RecordingsPage";
import { captureStatusKey } from "@/hooks/captureStatus";
import { createTestQueryClient } from "@/test/test-utils";
import { captureFailureReasonValues } from "@/types/control-api.generated";
import { captureFailuresFixture, captureStatusFixture as snapshot, emptyCaptureFixture, unavailableCaptureFixture } from "@/test/capture-fixtures";

const fetcher = vi.fn();
const reply = (value: unknown, status = 200) => new Response(status === 204 ? null : JSON.stringify(value), { status });
beforeEach(() => { fetcher.mockReset().mockImplementation(async () => reply(snapshot)); vi.stubGlobal("fetch", fetcher); });
afterEach(() => { vi.unstubAllGlobals(); });

// Counts are write acknowledgements for the live proxy, not claims of durable or lost data.
describe("live traffic capture status", () => {
    it("shows acknowledgement counts and an explicit warning about unconfirmed saves", async () => {
        render(<CaptureStatus />, { initialEntries: ["/ui"] });
        const alert = await screen.findByRole("alert");
        expect(alert).toHaveTextContent("3 capture saves are unconfirmed");
        expect(alert).toHaveTextContent("not a count of proven losses");
        expect(alert).toHaveTextContent("Recorder busy: 1"); expect(alert).toHaveTextContent("Saving was not confirmed: 2");
        const section = screen.getByRole("region", { name: "Main proxy capture" });
        expect(section).toHaveTextContent("Test-browser sessions, imports and crawler recordings are excluded"); expect(section).toHaveTextContent("Counts restart with the recorder");
        expect(section).toHaveTextContent("do not guarantee permanent retention");
        for (const [label, count] of [["Attempted", "9"], ["Confirmed saves", "4"], ["Saving now", "2"], ["Unconfirmed", "3"]]) expect(screen.getByText(label!).parentElement?.querySelector("dd")).toHaveTextContent(count!);
        expect(within(section).getAllByRole("button")).toHaveLength(1);
        expect(within(section).queryByRole("button", { name: /reset|clear/i })).not.toBeInTheDocument();
    });
    it("uses only friendly categories for every failure reason and drops private fields", async () => {
        fetcher.mockImplementation(async () => reply({ ...snapshot, attempted: 7, saved: 0, failed: 7, in_flight: 0, failures: Object.fromEntries(captureFailureReasonValues.map(reason => [reason, 1])), url: "https://private.test/?token=SECRET", raw_error: "PRIVATE_DATABASE_PATH" }));
        render(<CaptureStatus />, { initialEntries: ["/ui"] }); const alert = await screen.findByRole("alert");
        for (const label of ["Recorder busy", "Saving took too long", "Saving canceled", "Storage limit reached", "Record could not be processed", "Recorder closed", "Saving was not confirmed"]) expect(alert).toHaveTextContent(`${label}: 1`);
        expect(screen.getByRole("region", { name: "Main proxy capture" })).not.toHaveTextContent(/PRIVATE_|SECRET|private\.test|admission_timeout|write_error/);
    });
    it("does not invent a healthy zero state while loading or after a fetch failure", async () => {
        let fail!: (error: Error) => void;
        fetcher.mockImplementation(() => new Promise((_resolve, reject) => { fail = reject; }));
        render(<CaptureStatus />, { initialEntries: ["/ui"] });
        expect(screen.getByRole("status")).toHaveTextContent("Checking capture status"); expect(screen.queryByText("Confirmed saves")).not.toBeInTheDocument();
        act(() => fail(new TypeError("PRIVATE_URL https://private.test/SECRET")));
        expect(await screen.findByText(/Recording health is unknown/)).toBeInTheDocument();
        expect(screen.queryByText("Unconfirmed")).not.toBeInTheDocument(); expect(document.body).not.toHaveTextContent(/PRIVATE_|SECRET|private\.test/);
    });
    it("reports an unavailable provider without displaying its placeholder zero counters", async () => {
        fetcher.mockImplementation(async () => reply(unavailableCaptureFixture));
        render(<CaptureStatus />, { initialEntries: ["/ui"] });
        await screen.findByText("Capture status is unavailable for this server.");
        expect(screen.queryByText("Confirmed saves")).not.toBeInTheDocument(); expect(screen.queryByRole("alert")).not.toBeInTheDocument();
        expect(screen.getByRole("button", { name: "Refresh capture status" })).toBeEnabled();
    });
    it("keeps the last warning visible after refresh fails without exposing raw API errors", async () => {
        const client = createTestQueryClient();
        render(<QueryClientProvider client={client}><CaptureStatus /></QueryClientProvider>, { initialEntries: ["/ui"] });
        await screen.findByRole("alert");
        fetcher.mockImplementation(async () => reply({ error: "PRIVATE_DB_ERROR", message: "https://private.test/?token=SECRET", request_id: "PRIVATE_PATH" }, 503));
        fireEvent.click(screen.getByRole("button", { name: "Refresh capture status" }));
        await screen.findByText("Capture status could not be refreshed. Showing the last available snapshot.");
        expect(screen.getByRole("alert")).toHaveTextContent("3 capture saves are unconfirmed");
        expect(document.body).not.toHaveTextContent(/PRIVATE_|SECRET|private\.test/);
        expect(client.getQueryData(captureStatusKey)).toEqual(snapshot);
    });
    it("replaces old failures with the new process snapshot after restart", async () => {
        const client = createTestQueryClient();
        render(<QueryClientProvider client={client}><CaptureStatus /></QueryClientProvider>, { initialEntries: ["/ui"] }); await screen.findByRole("alert");
        fetcher.mockImplementation(async () => reply({ ...emptyCaptureFixture, since: "2026-10-19T12:00:00Z" }));
        fireEvent.click(screen.getByRole("button", { name: "Refresh capture status" }));
        await waitFor(() => expect(screen.queryByRole("alert")).not.toBeInTheDocument());
        expect(client.getQueryData(captureStatusKey)).toMatchObject({ failed: 0, since: "2026-10-19T12:00:00Z" });
    });
    it("keeps capture status independent of empty and filtered recording lists", async () => {
        fetcher.mockImplementation(async (url: string) => {
            if (url.endsWith("/capture-status")) return reply(snapshot);
            if (url.includes("/recordings/tree/page?")) return reply({ items: [], counts_scope: "page" });
            return reply(undefined, 204);
        });
        render(<RecordingsPage />, { initialEntries: ["/ui/recordings"] });
        await screen.findByRole("alert"); await screen.findByText("No recordings yet");
        fireEvent.change(screen.getByPlaceholderText("Filter by..."), { target: { value: "example.test" } });
        await waitFor(() => expect(fetcher.mock.calls.some(([url]) => String(url).includes("host=example.test"))).toBe(true));
        expect(screen.getByRole("alert")).toHaveTextContent("3 capture saves are unconfirmed");
        expect(fetcher.mock.calls.filter(([url]) => String(url).endsWith("/capture-status"))).toHaveLength(1);
    });
    it("renders a singular warning without depending on optional last-failure metadata", async () => {
        fetcher.mockImplementation(async () => reply({ ...emptyCaptureFixture, attempted: 1, failed: 1, failures: { ...captureFailuresFixture, closed: 1 } }));
        render(<CaptureStatus />, { initialEntries: ["/ui"] });
        expect(await screen.findByRole("alert")).toHaveTextContent("1 capture save is unconfirmed");
    });
});
