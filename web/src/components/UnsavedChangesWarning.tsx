import { useContext } from "react";
import { UNSAFE_DataRouterContext, useBeforeUnload, useBlocker } from "react-router-dom";
import { ConfirmDialog } from "./ConfirmDialog";

type Props = {
    when: boolean | (() => boolean);
    includeSearchChanges?: boolean;
    message?: string;
    confirmLabel?: string;
    onBlocked?: () => void;
};

// The callback also sees synchronous submit refs before an accepted command navigates.
export function UnsavedChangesWarning({ when, includeSearchChanges = true, message, confirmLabel, onBlocked }: Props) {
    const dataRouter = useContext(UNSAFE_DataRouterContext);
    const hasChanges = () => (typeof when === "function" ? when() : when);
    useBeforeUnload((event) => {
        if (!hasChanges()) return;
        event.preventDefault();
        event.returnValue = "";
    });
    return dataRouter ? (
        <RouteWarning
            when={hasChanges}
            includeSearchChanges={includeSearchChanges}
            message={message}
            confirmLabel={confirmLabel}
            onBlocked={onBlocked}
        />
    ) : null;
}

function RouteWarning({
    when,
    includeSearchChanges,
    message = "This form has changes. Leaving will close the current draft. Make sure any changes you need have been saved.",
    confirmLabel = "Leave without saving",
    onBlocked,
}: {
    when: () => boolean;
    includeSearchChanges: boolean;
    message?: string;
    confirmLabel?: string;
    onBlocked?: () => void;
}) {
    const blocker = useBlocker(({ currentLocation, nextLocation }) => {
        const blocked =
            when() &&
            (currentLocation.pathname !== nextLocation.pathname ||
                (includeSearchChanges && currentLocation.search !== nextLocation.search));
        // Notify only synchronous intent refs; the blocker still owns the user's choice.
        if (blocked) onBlocked?.();
        return blocked;
    });
    if (blocker.state !== "blocked") return null;
    return (
        <ConfirmDialog
            title="Leave this form?"
            message={message}
            confirmLabel={confirmLabel}
            cancelLabel="Stay"
            onConfirm={() => blocker.proceed()}
            onCancel={() => blocker.reset()}
        />
    );
}
