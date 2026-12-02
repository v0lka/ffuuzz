import { describe, expect, it, vi } from "vitest";
import { fireEvent, render, screen } from "@/test/test-utils";
import { InputDialog } from "../InputDialog";

describe("InputDialog native lifecycle", () => {
    it("focuses the input, cancels without submission and restores focus", () => {
        const trigger = document.createElement("button"); document.body.append(trigger); trigger.focus();
        const onCancel = vi.fn(), onConfirm = vi.fn();
        const view = render(<InputDialog title="New campaign" label="Name" onCancel={onCancel} onConfirm={onConfirm} />, { initialEntries: ["/ui"] });
        expect(screen.getByRole("textbox", { name: "Name" })).toHaveFocus();
        const dialog = screen.getByRole("dialog", { name: "New campaign" });
        const cancel = new Event("cancel", { cancelable: true }); fireEvent(dialog, cancel);
        expect(cancel.defaultPrevented).toBe(true); expect(onCancel).toHaveBeenCalledOnce(); expect(onConfirm).not.toHaveBeenCalled();
        view.unmount(); expect(trigger).toHaveFocus(); trigger.remove();
    });

    it("keeps caller cancellation guards and disabled submission effective on Escape", () => {
        const onCancel = vi.fn(), onConfirm = vi.fn();
        render(<InputDialog title="Saving" label="Name" initialValue="Draft" disabled readOnly onCancel={onCancel} onConfirm={onConfirm} />, { initialEntries: ["/ui"] });
        const dialog = screen.getByRole("dialog");
        const cancel = new Event("cancel", { cancelable: true }); fireEvent(dialog, cancel);
        expect(cancel.defaultPrevented).toBe(true); expect(dialog).toHaveAttribute("open");
        fireEvent.submit(screen.getByRole("textbox").closest("form")!);
        expect(onConfirm).not.toHaveBeenCalled(); expect(onCancel).toHaveBeenCalledOnce();
    });
});
