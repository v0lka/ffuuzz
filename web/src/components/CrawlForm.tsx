import { useEffect, useRef, useState } from "react";
import type { CrawlBrowserStep, CrawlConfig } from "@/types/crawl";
import { ActionError } from "./ActionError";

interface LoginDraft {
    url: string;
    method: string;
    headers: string;
    body: string;
    expect_status: number;
}
const limits = [
    ["max_depth", "Maximum depth", 0, 20, 1, 3],
    ["max_requests", "Maximum requests", 1, 10000, 1, 1000],
    ["rps", "Requests per second", 0.1, 1000, 0.1, 5],
    ["duration_sec", "Duration limit (seconds)", 1, 3600, 1, 300],
    ["request_timeout_ms", "Request timeout (ms)", 100, 120000, 1, 10000],
    ["max_body_bytes", "Maximum body bytes", 1024, 8388608, 1, 1048576],
] as const;
function objectJSON<T>(text: string, label: string, valid: (value: unknown) => boolean): Record<string, T> {
    let parsed: unknown;
    try {
        parsed = JSON.parse(text);
    } catch {
        throw new Error(`${label} must be valid JSON.`);
    }
    if (!parsed || typeof parsed !== "object" || Array.isArray(parsed) || !Object.values(parsed).every(valid))
        throw new Error(`${label} has invalid value types.`);
    return parsed as Record<string, T>;
}
export const crawlHeaders = (text: string) =>
    objectJSON<string[]>(
        text,
        "Headers JSON",
        (value) => Array.isArray(value) && value.every((item) => typeof item === "string"),
    );
const textB64 = (value: string, limit: number) => {
    const bytes = new TextEncoder().encode(value);
    if (bytes.length > limit) throw new Error("HTTP login body exceeds the configured body limit.");
    let binary = "";
    for (const byte of bytes) binary += String.fromCharCode(byte);
    return btoa(binary);
};

export function CrawlForm({
    pending,
    locked,
    completedId,
    onStart,
}: {
    pending: boolean;
    locked: boolean;
    completedId?: string;
    onStart: (config: CrawlConfig) => Promise<boolean>;
}) {
    const [target, setTarget] = useState("");
    const [mode, setMode] = useState<"http" | "browser">("http");
    const [prefix, setPrefix] = useState("/");
    const [origins, setOrigins] = useState("");
    const [numbers, setNumbers] = useState<Record<string, number>>(() =>
        Object.fromEntries(limits.map(([key, , , , , value]) => [key, value])),
    );
    const [robots, setRobots] = useState(true);
    const [methods, setMethods] = useState("GET HEAD");
    const [agent, setAgent] = useState("FFUUZZ-Crawler/1.0");
    const [headers, setHeaders] = useState("{}");
    const [cookies, setCookies] = useState("{}");
    const [login, setLogin] = useState<LoginDraft[]>([]);
    const [steps, setSteps] = useState<CrawlBrowserStep[]>([]);
    const [wait, setWait] = useState(1000);
    const [ready, setReady] = useState("");
    const [stepTimeout, setStepTimeout] = useState(10000);
    const [error, setError] = useState<Error | null>(null);
    const flight = useRef(false);
    // Receipt continuation can succeed outside this form, after the initial POST failed.
    useEffect(() => {
        if (completedId) {
            setHeaders("{}");
            setCookies("{}");
            setLogin([]);
            setSteps([]);
        }
    }, [completedId]);
    const updateLogin = (index: number, value: Partial<LoginDraft>) =>
        setLogin((previous) => previous.map((step, i) => (i === index ? { ...step, ...value } : step)));
    const updateStep = (index: number, value: Partial<CrawlBrowserStep>) =>
        setSteps((previous) => previous.map((step, i) => (i === index ? { ...step, ...value } : step)));

    // Credential drafts stay in page memory and are cleared after acknowledged creation.
    const submit = async (event: React.FormEvent) => {
        event.preventDefault();
        if (flight.current || pending || locked) return;
        setError(null);
        try {
            const url = new URL(target);
            if (!["http:", "https:"].includes(url.protocol) || url.username || url.password)
                throw new Error("Use an HTTP(S) target without URL credentials.");
            const scope = origins
                .split("\n")
                .map((value) => value.trim())
                .filter(Boolean);
            if (scope.length > 16) throw new Error("At most 16 additional scope origins are allowed.");
            for (const value of scope) {
                const origin = new URL(value);
                if (
                    !["http:", "https:"].includes(origin.protocol) ||
                    origin.username ||
                    origin.password ||
                    origin.search ||
                    origin.hash ||
                    !["", "/"].includes(origin.pathname)
                )
                    throw new Error("Scope entries must be HTTP(S) origins without paths, credentials or queries.");
            }
            if (login.reduce((sum, step) => sum + new TextEncoder().encode(step.body).length, 0) > 8388608)
                throw new Error("Combined HTTP login bodies must fit within 8 MiB.");
            const config: CrawlConfig = {
                target_url: target,
                mode,
                scope_origins: scope,
                path_prefix: prefix,
                max_depth: numbers.max_depth!,
                max_requests: numbers.max_requests!,
                rps: numbers.rps!,
                duration_sec: numbers.duration_sec!,
                request_timeout_ms: numbers.request_timeout_ms!,
                max_body_bytes: numbers.max_body_bytes!,
                respect_robots: robots,
                allowed_methods: methods
                    .split(/[\s,]+/)
                    .filter(Boolean)
                    .map((value) => value.toUpperCase()),
                user_agent: agent,
                headers: crawlHeaders(headers),
                cookies: objectJSON<string>(cookies, "Cookies JSON", (value) => typeof value === "string"),
                login: login.map((step) => ({
                    url: step.url,
                    method: step.method.toUpperCase(),
                    headers: crawlHeaders(step.headers),
                    body_b64: textB64(step.body, numbers.max_body_bytes!),
                    expect_status: step.expect_status,
                })),
                ...(mode === "browser"
                    ? {
                          browser_wait_ms: wait,
                          browser_ready_selector: ready,
                          browser_step_timeout_ms: stepTimeout,
                          browser_steps: steps,
                      }
                    : {}),
            };
            flight.current = true;
            if (await onStart(config)) {
                setHeaders("{}");
                setCookies("{}");
                setLogin([]);
                setSteps([]);
            }
        } catch (cause) {
            setError(cause instanceof Error ? cause : new Error("Check crawl settings."));
        } finally {
            flight.current = false;
        }
    };
    return (
        <form
            className="space-y-4 min-w-0"
            onInvalidCapture={(event) => (event.target as Element).closest("details")?.setAttribute("open", "")}
            onSubmit={(event) => {
                void submit(event);
            }}
        >
            <ActionError error={error} action="Check crawl settings" />
            <fieldset disabled={pending || locked} className="space-y-4 min-w-0">
                <div className="ff-row-fields">
                    <label className="text-sm">
                        Target URL
                        <input
                            aria-label="Crawl target URL"
                            type="url"
                            pattern="https?://.+"
                            required
                            maxLength={8192}
                            className="input w-full"
                            value={target}
                            onChange={(event) => setTarget(event.target.value)}
                        />
                    </label>
                    <label className="text-sm">
                        Mode
                        <select
                            aria-label="Crawl mode"
                            className="select w-full"
                            value={mode}
                            onChange={(event) => setMode(event.target.value as "http" | "browser")}
                        >
                            <option value="http">HTTP</option>
                            <option value="browser">Browser</option>
                        </select>
                    </label>
                    <label className="text-sm">
                        Path scope prefix
                        <input
                            aria-label="Path scope prefix"
                            required
                            pattern="/.*"
                            className="input w-full"
                            value={prefix}
                            onChange={(event) => setPrefix(event.target.value)}
                        />
                    </label>
                    <label className="text-sm">
                        Additional scope origins (one per line)
                        <textarea
                            aria-label="Additional scope origins"
                            className="textarea w-full"
                            value={origins}
                            onChange={(event) => setOrigins(event.target.value)}
                        />
                    </label>
                </div>
                <p className="text-xs opacity-70">
                    The target origin is included automatically. Depth 0 visits the starting page. Request limits
                    include redirects, robots, login and browser traffic.
                </p>
                {mode === "browser" && (
                    <p className="text-xs opacity-70">
                        Additional pages sharing the target cookie domain run in a sandbox. They can run scripts and
                        submit forms, but cannot use same-origin storage. With additional origins, browser requests need
                        Fetch Metadata to receive target credentials. Use HTTPS or a loopback target for authenticated
                        browser crawling across origins.
                    </p>
                )}
                <div className="grid sm:grid-cols-2 lg:grid-cols-3 gap-3">
                    {limits.map(([key, label, min, max, step]) => (
                        <label key={key} className="text-xs">
                            {label}
                            <input
                                aria-label={label}
                                type="number"
                                required
                                min={min}
                                max={max}
                                step={step}
                                className="input input-sm w-full"
                                value={numbers[key]}
                                onChange={(event) =>
                                    setNumbers((previous) => ({ ...previous, [key]: Number(event.target.value) }))
                                }
                            />
                        </label>
                    ))}
                </div>
                <label className="flex gap-2 items-center text-sm">
                    <input
                        className="checkbox checkbox-sm"
                        type="checkbox"
                        checked={robots}
                        onChange={(event) => setRobots(event.target.checked)}
                    />
                    Respect robots.txt
                </label>
                <details className="ff-form-details space-y-3">
                    <summary className="cursor-pointer font-semibold text-sm">Authentication and HTTP options</summary>
                    <p className="text-xs opacity-70">
                        Credentials are used for this job only. Drafts are not saved in browser storage. HTTP login
                        steps must stay within the target origin and path scope.
                    </p>
                    <label className="block text-sm">
                        Allowed methods
                        <input
                            aria-label="Allowed methods"
                            required
                            className="input w-full"
                            value={methods}
                            onChange={(event) => setMethods(event.target.value)}
                        />
                    </label>
                    <label className="block text-sm">
                        User agent
                        <input
                            aria-label="Crawler user agent"
                            maxLength={256}
                            className="input w-full"
                            value={agent}
                            onChange={(event) => setAgent(event.target.value)}
                        />
                    </label>
                    <label className="block text-sm">
                        Headers JSON (arrays of strings)
                        <textarea
                            aria-label="Crawl headers JSON"
                            spellCheck={false}
                            className="textarea w-full font-mono text-xs"
                            value={headers}
                            onChange={(event) => setHeaders(event.target.value)}
                        />
                    </label>
                    <label className="block text-sm">
                        Cookies JSON (string values)
                        <textarea
                            aria-label="Crawl cookies JSON"
                            spellCheck={false}
                            className="textarea w-full font-mono text-xs"
                            value={cookies}
                            onChange={(event) => setCookies(event.target.value)}
                        />
                    </label>
                    {login.map((step, index) => (
                        <div
                            key={index}
                            role="group"
                            aria-label={`HTTP login step ${index + 1}`}
                            className="border border-base-300 rounded p-3 space-y-2"
                        >
                            <p className="text-sm font-semibold">HTTP login step {index + 1}</p>
                            <label className="block text-xs">
                                URL
                                <input
                                    aria-label={`Login ${index + 1} URL`}
                                    required
                                    type="url"
                                    className="input input-sm w-full"
                                    value={step.url}
                                    onChange={(event) => updateLogin(index, { url: event.target.value })}
                                />
                            </label>
                            <label className="block text-xs">
                                Method
                                <input
                                    aria-label={`Login ${index + 1} method`}
                                    required
                                    className="input input-sm w-full"
                                    value={step.method}
                                    onChange={(event) => updateLogin(index, { method: event.target.value })}
                                />
                            </label>
                            <label className="block text-xs">
                                Headers JSON
                                <textarea
                                    aria-label={`Login ${index + 1} headers JSON`}
                                    className="textarea w-full text-xs font-mono"
                                    value={step.headers}
                                    onChange={(event) => updateLogin(index, { headers: event.target.value })}
                                />
                            </label>
                            <label className="block text-xs">
                                Body (UTF-8)
                                <textarea
                                    aria-label={`Login ${index + 1} body`}
                                    className="textarea w-full text-xs"
                                    value={step.body}
                                    onChange={(event) => updateLogin(index, { body: event.target.value })}
                                />
                            </label>
                            <label className="block text-xs">
                                Expected status (0 = any accepted status)
                                <input
                                    aria-label={`Login ${index + 1} expected status`}
                                    type="number"
                                    required
                                    min={0}
                                    max={399}
                                    className="input input-sm w-full"
                                    value={step.expect_status}
                                    onChange={(event) =>
                                        updateLogin(index, { expect_status: Number(event.target.value) })
                                    }
                                />
                            </label>
                            <button
                                type="button"
                                className="btn btn-xs"
                                onClick={() => setLogin((previous) => previous.filter((_, i) => i !== index))}
                            >
                                Remove HTTP login step {index + 1}
                            </button>
                        </div>
                    ))}
                    <button
                        type="button"
                        className="btn btn-sm"
                        disabled={login.length >= 10}
                        onClick={() =>
                            setLogin((previous) => [
                                ...previous,
                                { url: target, method: "POST", headers: "{}", body: "", expect_status: 0 },
                            ])
                        }
                    >
                        Add HTTP login step
                    </button>
                </details>
                {mode === "browser" && (
                    <details open className="ff-form-details space-y-3">
                        <summary className="cursor-pointer font-semibold text-sm">Browser setup</summary>
                        <p className="text-xs opacity-70">
                            Requires Chrome/Chromium configured on the server. Start with navigate within the target
                            origin and path scope. The click step activates the selected element in the verified
                            document without physical mouse events. CAPTCHA and SSO automation are not provided.
                        </p>
                        <div className="grid sm:grid-cols-2 gap-3">
                            <label className="text-xs">
                                Browser wait (ms; 0 uses server default)
                                <input
                                    aria-label="Browser wait (ms)"
                                    type="number"
                                    min={0}
                                    max={10000}
                                    required
                                    className="input input-sm w-full"
                                    value={wait}
                                    onChange={(event) => setWait(Number(event.target.value))}
                                />
                            </label>
                            <label className="text-xs">
                                Browser step timeout (ms)
                                <input
                                    aria-label="Browser step timeout (ms)"
                                    type="number"
                                    min={100}
                                    max={120000}
                                    required
                                    className="input input-sm w-full"
                                    value={stepTimeout}
                                    onChange={(event) => setStepTimeout(Number(event.target.value))}
                                />
                            </label>
                        </div>
                        <label className="block text-xs">
                            Ready selector (optional)
                            <input
                                aria-label="Browser ready selector"
                                maxLength={1024}
                                className="input input-sm w-full"
                                value={ready}
                                onChange={(event) => setReady(event.target.value)}
                            />
                        </label>
                        {steps.map((step, index) => (
                            <div
                                key={index}
                                role="group"
                                aria-label={`Browser step ${index + 1}`}
                                className="border border-base-300 rounded p-3 space-y-2"
                            >
                                <label className="block text-xs">
                                    Action
                                    <select
                                        aria-label={`Browser ${index + 1} action`}
                                        className="select select-sm w-full"
                                        value={step.action}
                                        onChange={(event) =>
                                            updateStep(index, {
                                                action: event.target.value as CrawlBrowserStep["action"],
                                                url: undefined,
                                                selector: undefined,
                                                value: undefined,
                                            })
                                        }
                                    >
                                        {["navigate", "fill", "click", "wait_visible"].map((action) => (
                                            <option key={action}>{action}</option>
                                        ))}
                                    </select>
                                </label>
                                {step.action === "navigate" ? (
                                    <label className="block text-xs">
                                        URL
                                        <input
                                            aria-label={`Browser ${index + 1} URL`}
                                            required
                                            type="url"
                                            className="input input-sm w-full"
                                            value={step.url ?? ""}
                                            onChange={(event) => updateStep(index, { url: event.target.value })}
                                        />
                                    </label>
                                ) : (
                                    <label className="block text-xs">
                                        Selector
                                        <input
                                            aria-label={`Browser ${index + 1} selector`}
                                            required
                                            maxLength={1024}
                                            className="input input-sm w-full"
                                            value={step.selector ?? ""}
                                            onChange={(event) => updateStep(index, { selector: event.target.value })}
                                        />
                                    </label>
                                )}
                                {step.action === "fill" && (
                                    <label className="block text-xs">
                                        Value
                                        <input
                                            aria-label={`Browser ${index + 1} value`}
                                            type="password"
                                            maxLength={4096}
                                            className="input input-sm w-full"
                                            value={step.value ?? ""}
                                            onChange={(event) => updateStep(index, { value: event.target.value })}
                                        />
                                    </label>
                                )}
                                <button
                                    type="button"
                                    className="btn btn-xs"
                                    onClick={() => setSteps((previous) => previous.filter((_, i) => i !== index))}
                                >
                                    Remove browser step {index + 1}
                                </button>
                            </div>
                        ))}
                        <button
                            type="button"
                            className="btn btn-sm"
                            disabled={steps.length >= 20}
                            onClick={() =>
                                setSteps((previous) => [
                                    ...previous,
                                    previous.length
                                        ? { action: "click", selector: "" }
                                        : { action: "navigate", url: target },
                                ])
                            }
                        >
                            Add browser step
                        </button>
                    </details>
                )}
                <button type="submit" className="btn btn-primary" disabled={pending || locked}>
                    {pending ? "Starting crawl…" : "Start crawl"}
                </button>
                {locked && (
                    <p className="text-xs opacity-70">
                        Resolve the saved attempt before editing settings. Wait for the current job to finish or stop it
                        before starting another.
                    </p>
                )}
            </fieldset>
        </form>
    );
}
