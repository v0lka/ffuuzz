import { afterEach, describe, expect, it, vi } from "vitest";
import { readAutopilotObservation, readAutopilotSnapshot, resumeAutopilotTask } from "@/api/autopilot";
import { autopilotFixture, autopilotObservation, autopilotReply, autopilotTaskID } from "@/test/autopilot-fixtures";
import { pausedAutopilotFixture, resumeReceipt } from "@/test/autopilot-resume-fixtures";
import { autopilotResumeRequest } from "@/hooks/autopilotResume";

afterEach(() => vi.unstubAllGlobals());
describe("Autopilot execution boundary", () => {
    it("keeps legacy snapshots valid and preserves execution in REST and SSE projections", () => {
        expect(readAutopilotSnapshot(autopilotFixture(), autopilotTaskID).execution).toBeUndefined();
        const snapshot = pausedAutopilotFixture();
        expect(readAutopilotSnapshot(snapshot, autopilotTaskID).execution).toEqual(snapshot.execution);
        expect(readAutopilotObservation(autopilotObservation(snapshot), autopilotTaskID, "4").snapshot.execution).toEqual(snapshot.execution);
    });
    it.each([
        null, { instance_id: undefined }, { instance_id: "invalid" }, { revision: 0 }, { revision: 1.5 }, { revision: Number.MAX_SAFE_INTEGER + 1 },
        { state: "idle" }, { phase: "unknown" }, { recovery: { start_ref: "invalid" } }, { recovery: null },
        { failure: { code: "PRIVATE_CODE", message: "private" } }, { failure: { code: "INVALID_STATE" } },
        { failure: { code: "INVALID_STATE", message: "x".repeat(4097) } }, { state: "running" },
    ])("rejects malformed present execution metadata %#", patch => {
        const snapshot = pausedAutopilotFixture();
        expect(() => readAutopilotSnapshot({ ...snapshot, execution: patch === null ? null : { ...snapshot.execution, ...patch } }, autopilotTaskID)).toThrow();
    });
    it("accepts extra metadata without interpreting it as recovery authority", () => {
        const snapshot = pausedAutopilotFixture();
        snapshot.execution!.recovery = undefined;
        const result = readAutopilotSnapshot({ ...snapshot, execution: { ...snapshot.execution, private_key: "PRIVATE_VALUE" } }, autopilotTaskID);
        expect(result.execution).toMatchObject({ instance_id: snapshot.execution!.instance_id, revision: 1 });
        expect(autopilotResumeRequest(result)).toBeUndefined();
    });
    it("posts only the public checkpoint with JSON and no idempotency key", async () => {
        const fetcher = vi.fn().mockImplementation(async () => autopilotReply(resumeReceipt(), 202)); vi.stubGlobal("fetch", fetcher);
        const body = autopilotResumeRequest(pausedAutopilotFixture())!;
        expect(await resumeAutopilotTask(autopilotTaskID, body)).toEqual(resumeReceipt());
        expect(fetcher.mock.calls[0]![0]).toBe(`/api/v1/autopilot/tasks/${autopilotTaskID}/resume`);
        const init = fetcher.mock.calls[0]![1] as RequestInit;
        expect(JSON.parse(String(init.body))).toEqual(body);
        expect(new Headers(init.headers).get("Content-Type")).toBe("application/json");
        expect(new Headers(init.headers).has("Idempotency-Key")).toBe(false);
    });
    it.each([200, 204])("rejects HTTP %s instead of treating it as acceptance", async status => {
        vi.stubGlobal("fetch", vi.fn(async () => new Response(status === 204 ? null : JSON.stringify(resumeReceipt()), { status })));
        await expect(resumeAutopilotTask(autopilotTaskID, autopilotResumeRequest(pausedAutopilotFixture())!)).rejects.toThrow();
    });
    it.each([
        { accepted: false }, { journaled: false, receipt: undefined },
        { receipt: { ...resumeReceipt().receipt!, kind: "task_stopped" } },
        { receipt: { ...resumeReceipt().receipt!, task_id: "77777777-7777-4777-8777-777777777777" } },
    ])("rejects a missing or unrelated Start receipt %#", patch => {
        vi.stubGlobal("fetch", vi.fn(async () => autopilotReply({ ...resumeReceipt(), ...patch }, 202)));
        return expect(resumeAutopilotTask(autopilotTaskID, autopilotResumeRequest(pausedAutopilotFixture())!)).rejects.toThrow();
    });
});
