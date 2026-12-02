import { useId, useState } from "react";
import { useModalDialog } from "@/hooks/useModalDialog";

interface Props {
    title: string;
    label: string;
    placeholder?: string;
    confirmLabel?: string;
    initialValue?: string;
    disabled?: boolean;
    readOnly?: boolean;
    children?: React.ReactNode;
    onConfirm: (value: string) => void;
    onCancel: () => void;
}

export function InputDialog({
    title,
    label,
    placeholder,
    confirmLabel = "Create",
    initialValue = "",
    disabled = false,
    readOnly = false,
    children,
    onConfirm,
    onCancel,
}: Props) {
    const [value, setValue] = useState(initialValue);
    const titleID = useId(),
        inputID = useId();
    const dialog = useModalDialog();

    const handleSubmit = (e: React.FormEvent) => {
        e.preventDefault();
        if (value.trim() && !disabled) {
            onConfirm(value.trim());
        }
    };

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
                    <p className="ff-page-eyebrow">DETAILS</p>
                    <h2 id={titleID} className="font-bold text-lg break-words">
                        {title}
                    </h2>
                </header>
                <form onSubmit={handleSubmit} className="mt-4 min-w-0">
                    <label htmlFor={inputID} className="block text-sm mb-2">
                        {label}
                    </label>
                    <input
                        id={inputID}
                        aria-label={label}
                        type="text"
                        className="input input-bordered w-full"
                        placeholder={placeholder}
                        value={value}
                        readOnly={readOnly}
                        onChange={(e) => setValue(e.target.value)}
                    />
                    <div className="modal-action">
                        <button type="button" className="btn" onClick={onCancel}>
                            Cancel
                        </button>
                        <button type="submit" className="btn btn-primary" disabled={disabled || !value.trim()}>
                            {confirmLabel}
                        </button>
                    </div>
                </form>
                {children && <div className="mt-4 min-w-0">{children}</div>}
            </div>
            <div className="modal-backdrop" onClick={onCancel} />
        </dialog>
    );
}
