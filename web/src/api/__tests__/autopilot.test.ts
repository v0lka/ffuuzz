import { afterEach, describe, expect, it, vi } from "vitest";
import { getAutopilotAttempt, getAutopilotManifest, getAutopilotReport, listAutopilotTasks, readAutopilotObservation, readAutopilotSnapshot, submitAutopilotCommand } from "@/api/autopilot";
import { autopilotAttemptID, autopilotFixture, autopilotObservation, autopilotReceipt, autopilotReply, autopilotReportID, autopilotTaskID, autopilotTimestamp } from "@/test/autopilot-fixtures";
const key = "99999999-9999-4999-8999-999999999999";
afterEach(() => vi.unstubAllGlobals());
describe("Autopilot public boundary", () => {
    it("accepts coherent snapshots and normalizes nullable empty lists", () => {
        const wire = { ...autopilotFixture(), resources: null, turns: null, delegations: null };
        expect(readAutopilotSnapshot(wire, autopilotTaskID)).toMatchObject({ resources: [], turns: [], delegations: [] });
    });
    it("accepts the explicit zero budget revision of legacy tasks", () => {
        expect(readAutopilotSnapshot(autopilotFixture(), autopilotTaskID).budget_revision).toBe(0);
    });
    it.each([undefined, null, -1, 0.5, "1", Number.MAX_SAFE_INTEGER + 1])("rejects an invalid budget revision %s", budget_revision => {
        expect(() => readAutopilotSnapshot({ ...autopilotFixture(), budget_revision }, autopilotTaskID)).toThrow();
    });
    it.each([undefined, "", "saved_analysis"])("preserves the saved planning mode %s", planning_mode => {
        const wire = autopilotFixture();
        expect(readAutopilotSnapshot({ ...wire, task: { ...wire.task, ...(planning_mode === undefined ? {} : { planning_mode }) } }, autopilotTaskID).task.planning_mode).toBe(planning_mode);
    });
    it.each([null, "unrestricted", "SAVED_ANALYSIS", "Saved_Analysis", 0, false])("rejects invalid saved planning mode %s", planning_mode => {
        const wire = autopilotFixture();
        expect(() => readAutopilotSnapshot({ ...wire, task: { ...wire.task, planning_mode } }, autopilotTaskID)).toThrow();
    });
    it.each(["identity", "watermark", "event-order", "event-duplicate", "future-event", "bounds", "counter"])("rejects invalid %s observations", scenario => {
        const frame = autopilotObservation();
        if (scenario === "identity") frame.snapshot.task.id = key;
        if (scenario === "watermark") frame.watermark++;
        if (scenario === "event-order") frame.events = [frame.events[0]!, { ...frame.events[0]!, seq: 1 }];
        if (scenario === "event-duplicate") frame.events = [frame.events[0]!, frame.events[0]!];
        if (scenario === "future-event") frame.events[0]!.seq++;
        if (scenario === "bounds") frame.snapshot.messages = Array(129).fill({ id: key, kind: "user", text: "x", applied: false });
        if (scenario === "counter") frame.snapshot.task.usage.model_calls = Number.MAX_SAFE_INTEGER + 1;
        expect(() => readAutopilotObservation(frame, autopilotTaskID)).toThrow();
    });
    it("validates the SSE event ID against the observation watermark", () => {
        expect(() => readAutopilotObservation(autopilotObservation(), autopilotTaskID, "2")).toThrow();
        expect(readAutopilotObservation(autopilotObservation(), autopilotTaskID, "3").watermark).toBe(3);
    });
    it("treats a retained-history gap as an authoritative reset snapshot", () => {
        const frame = autopilotObservation(autopilotFixture(400), true);
        expect(readAutopilotObservation(frame, autopilotTaskID, "400").snapshot.task.revision).toBe(400);
    });
    it("accepts empty task lists with HTTP 204", async () => {
        vi.stubGlobal("fetch", vi.fn().mockResolvedValue(new Response(null, { status: 204 })));
        expect(await listAutopilotTasks()).toEqual([]);
    });
    it.each(["plan", "stop"] as const)("submits %s without a body and keeps its canonical request key", async action => {
        const fetcher = vi.fn().mockResolvedValue(autopilotReply(autopilotReceipt(action), 202)); vi.stubGlobal("fetch", fetcher);
        await submitAutopilotCommand(action, autopilotTaskID, key, undefined);
        expect(fetcher.mock.calls[0]![0]).toBe(`/api/v1/autopilot/tasks/${autopilotTaskID}/${action}`);
        const init = fetcher.mock.calls[0]![1]; expect(init.body).toBeUndefined(); expect(new Headers(init.headers).get("Idempotency-Key")).toBe(key);
        await expect(submitAutopilotCommand(action, autopilotTaskID, key, {})).rejects.toThrow();
        expect(fetcher).toHaveBeenCalledOnce();
    });
    it("rejects a successful acknowledgement for another task", async () => {
        vi.stubGlobal("fetch", vi.fn().mockResolvedValue(autopilotReply({ ...autopilotReceipt(), receipt: { ...autopilotReceipt().receipt!, task_id: key } }, 202)));
        await expect(submitAutopilotCommand("start", autopilotTaskID, key, {})).rejects.toThrow();
    });
    it("checks exact report, manifest page and attempt identities", async () => {
        const fetcher = vi.fn().mockResolvedValue(autopilotReply({ findings: [], total: 0, limit: 50, offset: 50 })); vi.stubGlobal("fetch", fetcher);
        await expect(getAutopilotManifest(autopilotTaskID, autopilotReportID, 0)).rejects.toThrow();
        fetcher.mockResolvedValue(autopilotReply({}));
        await expect(getAutopilotReport(autopilotTaskID, autopilotReportID)).rejects.toThrow();
        await expect(getAutopilotAttempt(autopilotTaskID, autopilotAttemptID)).rejects.toThrow();
    });
    it("submits continuation only to its exact step route with the explicit body", async () => {
        const step = "77777777-7777-4777-8777-777777777777";
        const body = { expected_revision: 3, delegation_id: key, answer_ids: [autopilotAttemptID], acknowledge_previous_effects: true };
        const fetcher = vi.fn().mockResolvedValue(autopilotReply(autopilotReceipt("step_continued"), 202));
        vi.stubGlobal("fetch", fetcher);
        await submitAutopilotCommand("continue", autopilotTaskID, key, body, undefined, step);
        expect(fetcher.mock.calls[0]![0]).toBe(`/api/v1/autopilot/tasks/${autopilotTaskID}/steps/${step}/continue`);
        expect(JSON.parse(fetcher.mock.calls[0]![1].body)).toEqual(body);
        await expect(submitAutopilotCommand("continue", autopilotTaskID, key, body)).rejects.toThrow();
        await expect(submitAutopilotCommand("continue", autopilotTaskID, key, body, undefined, "untrusted-step")).rejects.toThrow();
        expect(fetcher).toHaveBeenCalledOnce();
    });
    it("preserves required reporting and defaults absent legacy reporting policy to advisory", async () => {
        const saved = { schema_version: 1, kind: "task_report", task_id: autopilotTaskID, source_ref: autopilotReportID, source_sha256: "a".repeat(64), facts_sha256: "b".repeat(64), reporting_status: "not_requested", pending_steps: [], fallback: true, summary: "Retained task facts", priority_finding_ids: [], recommendations: [], limitations: [], questions: [], question_refs: [], question_count: 0, accounting: autopilotFixture().task.usage, accounting_revision: 3, created_at: autopilotTimestamp, completion_eligible: false, manifest_complete: true };
        const fetcher = vi.fn().mockResolvedValue(autopilotReply(saved));
        vi.stubGlobal("fetch", fetcher);
        expect((await getAutopilotReport(autopilotTaskID, autopilotReportID)).reporter_required).toBe(false);
        fetcher.mockResolvedValue(autopilotReply({ ...saved, reporter_required: true }));
        expect((await getAutopilotReport(autopilotTaskID, autopilotReportID)).reporter_required).toBe(true);
    });
    it.each(["delegation", "question", "duplicate_answers", "answer_limit", "blocker", "ready", "affected_zero", "affected_limit", "successor", "origin"])('rejects invalid continuation %s metadata', fault => {
        const wire = autopilotFixture();
        const option = { delegation_id: key, question_ids: [autopilotAttemptID], answer_ids: [autopilotReportID], affected_steps: 1, requires_effects_acknowledgement: false, ready: true, blocker: "" };
        if (fault === "delegation") option.delegation_id = "untrusted-delegation";
        if (fault === "question") option.question_ids = ["untrusted-question"];
        if (fault === "duplicate_answers") option.answer_ids = [autopilotReportID, autopilotReportID];
        if (fault === "answer_limit") {
            option.question_ids = Array.from({ length: 9 }, (_, index) => `aaaaaaaa-aaaa-4aaa-8aaa-${String(index + 1).padStart(12, "0")}`);
            option.answer_ids = Array.from({ length: 9 }, (_, index) => `bbbbbbbb-bbbb-4bbb-8bbb-${String(index + 1).padStart(12, "0")}`);
        }
        if (fault === "blocker") option.blocker = "MODEL_GRANTED_PERMISSION";
        if (fault === "ready") option.blocker = "WAITING_ANSWERS";
        if (fault === "affected_zero") option.affected_steps = 0;
        if (fault === "affected_limit") option.affected_steps = 33;
        wire.steps[0]!.continuation = option;
        if (fault === "successor") wire.steps[0]!.continued_by_step_id = "untrusted-successor";
        if (fault === "origin") wire.messages = [{ id: key, kind: "question", text: "Saved question", applied: false, origin_delegation_id: "untrusted-origin" }];
        expect(() => readAutopilotSnapshot(wire, autopilotTaskID)).toThrow();
    });
});

describe("Autopilot manifest page bounds", () => {
    const findings = (count: number) => Array.from({ length: count }, (_, index) => ({ finding_ref: `aaaaaaaa-aaaa-4aaa-8aaa-${String(index + 1).padStart(12, "0")}`, run_refs: [], type: "TIMEOUT", status: "CONFIRMED", severity: "HIGH", evidence_ref: "", evidence_state: "unavailable", evidence: null }));

    // Empty pages remain successful observations, including past the last finding.
    it.each([
        { offset: 0, total: 0, count: 0 },
        { offset: 50, total: 0, count: 0 },
        { offset: 50, total: 49, count: 0 },
        { offset: 50, total: 50, count: 0 },
        { offset: 50, total: 51, count: 1 },
        { offset: 50, total: 100, count: 50 },
        { offset: 100, total: 51, count: 0 },
    ])("accepts $count findings at offset $offset with total $total", async ({ offset, total, count }) => {
        const value = { findings: findings(count), offset, total, limit: 50 };
        const fetcher = vi.fn().mockResolvedValue(autopilotReply(value)); vi.stubGlobal("fetch", fetcher);
        const controller = new AbortController();
        expect(await getAutopilotManifest(autopilotTaskID, autopilotReportID, offset, controller.signal)).toEqual(value);
        expect(fetcher).toHaveBeenCalledExactlyOnceWith(`/api/v1/autopilot/tasks/${autopilotTaskID}/reports/${autopilotReportID}/manifest?limit=50&offset=${offset}`, expect.objectContaining({ method: "GET", signal: controller.signal }));
    });

    // Clamping the remaining count must not relax page identity or size checks.
    it.each([
        { scenario: "wrong echoed offset", requested: 0, offset: 50, total: 0, count: 0, limit: 50 },
        { scenario: "wrong echoed limit", requested: 50, offset: 50, total: 0, count: 0, limit: 49 },
        { scenario: "nonempty beyond total", requested: 50, offset: 50, total: 0, count: 1, limit: 50 },
        { scenario: "rows beyond the remaining tail", requested: 50, offset: 50, total: 51, count: 2, limit: 50 },
        { scenario: "rows beyond the page size", requested: 0, offset: 0, total: 100, count: 51, limit: 50 },
    ])("rejects $scenario without repeating the read", async ({ requested, offset, total, count, limit }) => {
        const fetcher = vi.fn().mockResolvedValue(autopilotReply({ findings: findings(count), offset, total, limit })); vi.stubGlobal("fetch", fetcher);
        await expect(getAutopilotManifest(autopilotTaskID, autopilotReportID, requested)).rejects.toThrow(/invalid.*(?:findings page|page)/);
        expect(fetcher).toHaveBeenCalledOnce();
    });
});
