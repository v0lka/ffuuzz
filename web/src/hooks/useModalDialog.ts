import { useLayoutEffect, useRef } from "react";
import { isAPIAuthRequired, useAPIAuthRequired } from "@/api/access";

// Suspend native modality while the token form owns keyboard focus.
export function useModalDialog(open = true) {
    const ref = useRef<HTMLDialogElement>(null);
    const authRequired = useAPIAuthRequired();
    useLayoutEffect(() => {
        const dialog = ref.current;
        if (!open || !dialog || isAPIAuthRequired()) return;
        const previous = document.activeElement;
        if (!dialog.open) {
            if (dialog.showModal) dialog.showModal();
            else dialog.setAttribute("open", "");
        }
        return () => {
            if (dialog.close) dialog.close();
            else dialog.removeAttribute("open");
            if (!isAPIAuthRequired() && previous instanceof HTMLElement && previous.isConnected) previous.focus();
        };
    }, [open, authRequired]);
    return ref;
}
