import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { act, render, screen } from "@testing-library/react";
import { WorkProgress } from "@/components/WorkProgress";

const start = "2026-11-02T12:00:00Z";
beforeEach(() => { vi.useFakeTimers(); vi.setSystemTime(new Date("2026-11-02T12:00:10Z")); });
afterEach(() => { vi.useRealTimers(); });

it("updates active elapsed time, freezes at the server finish and releases timers", () => {
    const view = render(<WorkProgress label="Running checks" phase="active" since={start} />);
    expect(screen.getByText("10s")).toBeInTheDocument();
    act(() => { vi.advanceTimersByTime(3000); });
    expect(screen.getByText("13s")).toBeInTheDocument();
    view.rerender(<WorkProgress label="Campaign ended" phase="finished" since={start} until="2026-11-02T12:00:12Z" />);
    act(() => { vi.advanceTimersByTime(10000); });
    expect(screen.getByText("12s")).toBeInTheDocument();
    expect(vi.getTimerCount()).toBe(0);
    view.unmount();
    expect(vi.getTimerCount()).toBe(0);
});

it("counts queue waiting with an explicit label and stops observing on unmount", () => {
    const view = render(<WorkProgress label="Queued" phase="queued" since={start} timingLabel="Since queued" />);
    expect(screen.getByText(/Since queued/)).toBeInTheDocument();
    act(() => { vi.advanceTimersByTime(2000); });
    expect(screen.getByText("12s")).toBeInTheDocument();
    view.unmount(); expect(vi.getTimerCount()).toBe(0);
});

it.each(["waiting", "unknown", "finished", "error"] as const)("uses a frozen saved bound in %s state", phase => {
    render(<WorkProgress label="Saved state" phase={phase} since={start} asOf="2026-11-02T12:00:04Z" />);
    expect(screen.getByText(/Elapsed at saved update/)).toBeInTheDocument();
    expect(screen.getByText("4s")).toBeInTheDocument();
    act(() => { vi.advanceTimersByTime(9000); });
    expect(screen.getByText("4s")).toBeInTheDocument();
    expect(vi.getTimerCount()).toBe(0);
});

it("does not invent an end time when waiting or terminal timestamps are missing", () => {
    const view = render(<WorkProgress label="Waiting for response" phase="waiting" since={start} />);
    expect(view.container.querySelector("time")).toBeNull();
    view.rerender(<WorkProgress label="Finished" phase="finished" since={start} />);
    expect(view.container.querySelector("time")).toBeNull();
    expect(vi.getTimerCount()).toBe(0);
});

it.each([undefined, "not-a-date", "0001-01-01T00:00:00Z", "2026-11-02T12:01:00Z"])("does not tick or show a negative duration for %s", since => {
    const view = render(<WorkProgress label="Running" phase="active" since={since} />);
    expect(view.container.querySelector("time")).toBeNull();
    expect(vi.getTimerCount()).toBe(0);
});

it("shows a bounded item percentage independently of the job outcome", () => {
    render(<WorkProgress label="Partial" phase="error" completed={5} total={5} />);
    expect(screen.getByRole("progressbar", { name: "Items processed" })).toHaveAttribute("value", "5");
    expect(screen.getByText("(100%)")).toBeInTheDocument();
    expect(screen.getByText("Partial")).toBeInTheDocument();
    expect(screen.queryByText("Completed")).toBeNull();
});

it.each([[3, undefined], [0, 0], [6, 5], [-1, 5], [1.5, 5], [2, Infinity]])("omits percent for unavailable or inconsistent totals (%s / %s)", (completed, total) => {
    render(<WorkProgress label="Collecting traffic" phase="active" completed={completed} total={total} />);
    expect(screen.queryByRole("progressbar")).toBeNull();
    expect(screen.queryByText(/%/)).toBeNull();
});
