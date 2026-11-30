import { useId } from "react";
import { useModalDialog } from "@/hooks/useModalDialog";

interface Props {
    title: string;
    message: string;
    confirmLabel?: string;
    cancelLabel?: string;
    onConfirm: () => void;
    onCancel: () => void;
}

export function ConfirmDialog({
    title,
    message,
    confirmLabel = "Confirm",
    cancelLabel = "Cancel",
    onConfirm,
    onCancel,
}: Props) {
    const titleID = useId();
    const dialog = useModalDialog();
    return (
        <dialog
            ref={dialog}
            className="modal ff-modal"
            aria-labelledby={titleID}
            onCancel={(event) => {
                event.preventDefault();
                onCancel();
            }}
        >
            <div className="modal-box">
                <header className="ff-modal-header">
                    <p className="ff-page-eyebrow">CONFIRMATION</p>
                    <h2 id={titleID} className="font-bold text-lg break-words">
                        {title}
                    </h2>
                </header>
                <p className="text-sm break-words my-4">{message}</p>
                <div className="modal-action">
                    <button type="button" className="btn" onClick={onCancel}>
                        {cancelLabel}
                    </button>
                    <button type="button" className="btn btn-error" onClick={onConfirm}>
                        {confirmLabel}
                    </button>
                </div>
            </div>
            <div className="modal-backdrop" onClick={onCancel} />
        </dialog>
    );
}
