import { createContext, useCallback, useContext, useEffect, useId, useMemo, useState, type ReactNode } from "react";
import { useLocation } from "react-router-dom";
import type { WorkPhase } from "@/components/WorkProgress";

export interface ObservedActivity {
    label: string;
    phase: WorkPhase;
    kind?: "autopilot";
    detail?: string;
    updatedAt?: string;
    attention?: boolean;
    href?: string;
}

type ActivityContext = {
    items: ReadonlyMap<string, ObservedActivity>;
    href: string;
    publish: (owner: string, item: ObservedActivity) => () => void;
};
const Context = createContext<ActivityContext | null>(null);

// Open workspaces report their existing observations; this adds no work or polling.
export function ObservedActivityProvider({ children }: { children: ReactNode }) {
    const { pathname, search, hash } = useLocation();
    const [items, setItems] = useState<ReadonlyMap<string, ObservedActivity>>(() => new Map());
    const publish = useCallback((owner: string, item: ObservedActivity) => {
        setItems((current) => new Map(current).set(owner, item));
        return () => {
            setItems((current) => {
                if (current.get(owner) !== item) return current;
                const next = new Map(current);
                next.delete(owner);
                return next;
            });
        };
    }, []);
    const value = useMemo(
        () => ({ items, publish, href: pathname + search + hash }),
        [items, publish, pathname, search, hash],
    );
    return <Context.Provider value={value}>{children}</Context.Provider>;
}

export function useObservedActivities() {
    return useContext(Context)?.items;
}

export function useObservedActivity(item: ObservedActivity | null) {
    const context = useContext(Context);
    const owner = useId();
    const publish = context?.publish;
    const href =
        item?.href?.startsWith("#") && context ? context.href.split("#")[0] + item.href : (item?.href ?? context?.href);
    const label = item?.label;
    const phase = item?.phase;
    const kind = item?.kind;
    const detail = item?.detail;
    const updatedAt = item?.updatedAt;
    const attention = item?.attention;
    useEffect(() => {
        if (!publish || !label || !phase || phase === "finished") return;
        return publish(owner, { label, phase, kind, detail, updatedAt, attention, href });
    }, [publish, owner, label, phase, kind, detail, updatedAt, attention, href]);
}
