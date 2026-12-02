import { useEffect } from "react";
import { useLocation } from "react-router-dom";

// The page owns readiness: a section can appear after its route has loaded.
export function useSectionScroll({
    prefix,
    ready = true,
    focus = false,
}: {
    prefix: string;
    ready?: boolean;
    focus?: boolean;
}) {
    const { hash, key } = useLocation();
    useEffect(() => {
        if (!ready || !hash.startsWith(`#${prefix}`)) return;
        const target = document.getElementById(hash.slice(1));
        target?.scrollIntoView?.({ block: "start" });
        if (focus) target?.focus({ preventScroll: true });
    }, [prefix, ready, focus, hash, key]);
}
