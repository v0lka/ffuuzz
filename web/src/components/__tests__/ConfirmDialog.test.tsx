import { describe, it, expect, vi } from "vitest";
import { render, screen, fireEvent } from "@/test/test-utils";
import { ConfirmDialog } from "@/components/ConfirmDialog";

const ROUTE = { initialEntries: ["/ui"] };

// ConfirmDialog

describe("ConfirmDialog", () => {
    it("opens natively, routes Escape through cancellation and restores the invoking control", () => {
        const trigger = document.createElement("button");
        document.body.append(trigger); trigger.focus();
        const onCancel = vi.fn(), onConfirm = vi.fn();
        const view = render(<ConfirmDialog title="Remove item" message="Proceed?" onCancel={onCancel} onConfirm={onConfirm} />, ROUTE);
        const dialog = screen.getByRole("dialog", { name: "Remove item" });
        expect(dialog).toHaveAttribute("open");
        expect(screen.getByRole("button", { name: "Cancel" })).toHaveFocus();
        const cancel = new Event("cancel", { cancelable: true });
        fireEvent(dialog, cancel);
        expect(cancel.defaultPrevented).toBe(true);
        expect(onCancel).toHaveBeenCalledOnce(); expect(onConfirm).not.toHaveBeenCalled();
        view.unmount(); expect(trigger).toHaveFocus(); trigger.remove();
    });

    it("renders title and message", () => {
        render(
            <ConfirmDialog
                title="Delete Item"
                message='Are you sure you want to delete "example"?'
                onConfirm={vi.fn()}
                onCancel={vi.fn()}
            />,
            ROUTE,
        );

        expect(screen.getByText("Delete Item")).toBeInTheDocument();
        expect(
            screen.getByText('Are you sure you want to delete "example"?'),
        ).toBeInTheDocument();
    });


    it('renders default "Confirm" button label when confirmLabel not provided', () => {
        render(
            <ConfirmDialog
                title="Confirm Action"
                message="Proceed?"
                onConfirm={vi.fn()}
                onCancel={vi.fn()}
            />,
            ROUTE,
        );

        expect(screen.getByText("Confirm")).toBeInTheDocument();
    });


    it("renders custom confirm button label when provided", () => {
        render(
            <ConfirmDialog
                title="Remove Item"
                message="Really?"
                confirmLabel="Delete"
                onConfirm={vi.fn()}
                onCancel={vi.fn()}
            />,
            ROUTE,
        );

        expect(screen.getByText("Delete")).toBeInTheDocument();
    });


    it("clicking Cancel calls onCancel", async () => {
        const onCancel = vi.fn();
        render(
            <ConfirmDialog
                title="T"
                message="M"
                onConfirm={vi.fn()}
                onCancel={onCancel}
            />,
            ROUTE,
        );

        const cancelBtn = screen.getByText("Cancel");
        cancelBtn.click();
        expect(onCancel).toHaveBeenCalledTimes(1);
    });


    it("clicking Confirm calls onConfirm", async () => {
        const onConfirm = vi.fn();
        render(
            <ConfirmDialog
                title="T"
                message="M"
                onConfirm={onConfirm}
                onCancel={vi.fn()}
            />,
            ROUTE,
        );

        const confirmBtn = screen.getByText("Confirm");
        confirmBtn.click();
        expect(onConfirm).toHaveBeenCalledTimes(1);
    });


    it("clicking backdrop calls onCancel", () => {
        const onCancel = vi.fn();
        render(
            <ConfirmDialog
                title="T"
                message="M"
                onConfirm={vi.fn()}
                onCancel={onCancel}
            />,
            ROUTE,
        );

        const backdrop = document.querySelector(".modal-backdrop")!;
        fireEvent.click(backdrop);
        expect(onCancel).toHaveBeenCalledTimes(1);
    });
});
