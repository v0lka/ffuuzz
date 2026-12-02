import { useEffect } from "react";

// Editing, dialogs and modified key combinations retain their native behavior.
export function shortcutBlocked(event: KeyboardEvent): boolean {
    if (
        event.defaultPrevented ||
        event.repeat ||
        event.isComposing ||
        event.altKey ||
        event.ctrlKey ||
        event.metaKey ||
        event.shiftKey
    )
        return true;
    const target = event.target instanceof Element ? event.target : document.activeElement;
    if (
        target?.closest(
            'input,textarea,select,[contenteditable]:not([contenteditable="false"]),[role="textbox"],[role="combobox"],[role="menu"],dialog,[aria-modal="true"]',
        )
    )
        return true;
    return !!document.querySelector('dialog[open],dialog.modal-open,[aria-modal="true"]');
}

export function useKeyboardShortcuts(actions: Record<string, () => void>) {
    useEffect(() => {
        const handle = (event: KeyboardEvent) => {
            if (shortcutBlocked(event)) return;
            if (event.key === "Enter" && (event.target as Element | null)?.closest?.("button,a,summary")) return;
            const action = actions[event.key];
            if (action) {
                event.preventDefault();
                action();
            }
        };
        document.addEventListener("keydown", handle);
        return () => document.removeEventListener("keydown", handle);
    }, [actions]);
}
