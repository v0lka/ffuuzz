const backendOrigin = "http://localhost:8081";
const devOrigins = new Set(["http://localhost:5173", "http://127.0.0.1:5173", "http://[::1]:5173"]);

// Only the explicit local Vite origins are translated. Foreign browser origins stay rejected.
export function devProxyHeaders(headers: Record<string, string | string[] | undefined>): Record<string, string> {
    const origin = headers.origin,
        referer = headers.referer;
    if (origin !== undefined && (typeof origin !== "string" || !devOrigins.has(origin))) return {};
    const result: Record<string, string> = {};
    if (origin) result.Origin = backendOrigin;
    if (typeof referer === "string" && !/[\s\\\x00-\x1f\x7f]/.test(referer)) {
        try {
            const url = new URL(referer);
            if (devOrigins.has(url.origin) && !url.username && !url.password)
                result.Referer = backendOrigin + url.pathname + url.search;
        } catch {
            /* Invalid and foreign referers retain the backend's existing rejection. */
        }
    }
    return result;
}
