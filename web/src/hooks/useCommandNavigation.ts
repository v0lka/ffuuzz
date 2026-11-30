import { useLayoutEffect, useRef } from "react";
import { useLocation } from "react-router-dom";
import { getAPIAccessRevision, isAPIAuthRequired } from "@/api/access";

// An accepted command outlives the access and screen that initiated it.
export function useCommandNavigation() {
    const { key } = useLocation();
    const screen = useRef<object | null>(null);
    useLayoutEffect(() => {
        screen.current = {};
        return () => {
            screen.current = null;
        };
    }, [key]);
    return () => {
        const source = screen.current;
        const revision = getAPIAccessRevision();
        return () =>
            source !== null && screen.current === source && revision === getAPIAccessRevision() && !isAPIAuthRequired();
    };
}
