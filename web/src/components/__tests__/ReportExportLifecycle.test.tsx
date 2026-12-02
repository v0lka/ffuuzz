import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { render, screen, fireEvent, act, waitFor } from "@testing-library/react";
import { useState, useLayoutEffect, startTransition } from "react";
import { createRoot } from "react-dom/client";
import { flushSync } from "react-dom";
import { ReportExport } from "@/components/ReportExport";
import { downloadBlob } from "@/utils/download";
import { requireAPIToken, setAPIToken } from "@/api/access";
vi.mock("@/utils/download", () => ({ downloadBlob: vi.fn() }));
beforeEach(() => {
    vi.mocked(downloadBlob).mockClear();
});
afterEach(() => {
    setAPIToken("");
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
});
function delayedNativeClose() {
    const queue: Array<() => void> = [];
    vi.spyOn(HTMLDialogElement.prototype, "close").mockImplementation(function (this: HTMLDialogElement) {
        if (!this.open) return;
        this.open = false;
        const dialog = this;
        queue.push(() => dialog.dispatchEvent(new Event("close")));
    });
    return () =>
        act(() => {
            for (const dispatch of queue.splice(0)) dispatch();
        });
}
it("ignores an asynchronous auth-suspension close event after a new authenticated export is open", async () => {
    const dispatch = delayedNativeClose();
    let finishNew!: (response: Response) => void;
    const fetcher = vi.fn().mockImplementation(
        () =>
            new Promise<Response>((resolve) => {
                finishNew = resolve;
            }),
    );
    vi.stubGlobal("fetch", fetcher);
    render(<ReportExport mode="campaign" campaignId="synthetic" />);
    fireEvent.click(screen.getByRole("button", { name: "Export report" }));
    fireEvent.change(screen.getByLabelText("Report title"), { target: { value: "Retained title" } });
    act(() => requireAPIToken());
    act(() => setAPIToken("restored"));
    fireEvent.click(screen.getByRole("button", { name: "Download report" }));
    const signal = fetcher.mock.calls[0]![1].signal as AbortSignal;
    dispatch();
    expect(screen.getByRole("dialog")).toBeInTheDocument();
    expect(screen.getByLabelText("Report title")).toHaveValue("Retained title");
    expect(signal.aborted).toBe(false);
    await act(async () => finishNew(new Response("fresh")));
    expect(downloadBlob).toHaveBeenCalledTimes(1);
});
it("ignores delayed suspension events after availability is restored and a source owner is replaced", async () => {
    const dispatch = delayedNativeClose();
    const fetcher = vi.fn().mockImplementation(() => new Promise<Response>(() => {}));
    vi.stubGlobal("fetch", fetcher);
    const page = render(<ReportExport mode="campaign" campaignId="first" />);
    fireEvent.click(screen.getByRole("button", { name: "Export report" }));
    fireEvent.change(screen.getByLabelText("Report title"), { target: { value: "Retained title" } });
    page.rerender(<ReportExport mode="campaign" campaignId="first" available={false} />);
    page.rerender(<ReportExport mode="campaign" campaignId="first" />);
    dispatch();
    expect(screen.getByLabelText("Report title")).toHaveValue("Retained title");
    page.rerender(<ReportExport mode="campaign" campaignId="second" />);
    fireEvent.click(screen.getByRole("button", { name: "Export report" }));
    fireEvent.click(screen.getByRole("button", { name: "Download report" }));
    const signal = fetcher.mock.calls[0]![1].signal as AbortSignal;
    dispatch();
    expect(screen.getByRole("dialog")).toBeInTheDocument();
    expect(signal.aborted).toBe(false);
});
it("revokes the old body reader before a transition source change commits", async () => {
    let change!: (value: string) => void, finishBody!: (value: Blob) => void, signal!: AbortSignal;
    let abortedAtNewLayout: boolean | undefined;
    let finishCommit!: () => void;
    const committed = new Promise<void>((resolve) => {
        finishCommit = resolve;
    });
    const fetcher = vi.fn().mockImplementation(async (_url: string, init: RequestInit) => {
        signal = init.signal as AbortSignal;
        return {
            ok: true,
            status: 200,
            blob: () =>
                new Promise<Blob>((resolve) => {
                    finishBody = resolve;
                }),
        };
    });
    vi.stubGlobal("fetch", fetcher);
    function Host() {
        const [id, setID] = useState("first");
        change = setID;
        useLayoutEffect(() => {
            if (id === "second") {
                abortedAtNewLayout = signal.aborted;
                finishBody(new Blob(["old body after source removal"]));
                finishCommit();
            }
        }, [id]);
        return <ReportExport mode="campaign" campaignId={id} />;
    }
    const container = document.createElement("div");
    document.body.append(container);
    const root = createRoot(container);
    try {
        act(() => flushSync(() => root.render(<Host />)));
        fireEvent.click(screen.getByRole("button", { name: "Export report" }));
        fireEvent.click(screen.getByRole("button", { name: "Download report" }));
        await waitFor(() => expect(finishBody).toBeDefined());
        // A real transition must commit outside act: act drains passive cleanups before
        // promise continuations and would hide the user-visible scheduling gap.
        const testEnvironment = globalThis as typeof globalThis & { IS_REACT_ACT_ENVIRONMENT?: boolean };
        const previousActEnvironment = testEnvironment.IS_REACT_ACT_ENVIRONMENT;
        testEnvironment.IS_REACT_ACT_ENVIRONMENT = false;
        try {
            startTransition(() => change("second"));
            await committed;
            await new Promise((resolve) => setTimeout(resolve, 0));
        } finally {
            testEnvironment.IS_REACT_ACT_ENVIRONMENT = previousActEnvironment;
        }
        expect({ abortedAtNewLayout, downloadCalls: vi.mocked(downloadBlob).mock.calls.length }).toEqual({
            abortedAtNewLayout: true,
            downloadCalls: 0,
        });
    } finally {
        act(() => root.unmount());
        container.remove();
    }
});
