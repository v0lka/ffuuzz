export type TrafficWorkspace = "library" | "browser" | "import" | "proxy";

export function trafficWorkspace(params: URLSearchParams): TrafficWorkspace {
    const capture = params.get("capture");
    if (capture === "browser" || capture === "import" || capture === "proxy") return capture;
    return params.has("browser_session") ? "browser" : "library";
}
