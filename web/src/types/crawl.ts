export interface CrawlBrowserStep {
    action: "navigate" | "fill" | "click" | "wait_visible";
    url?: string;
    selector?: string;
    value?: string;
}
export interface CrawlLoginStep {
    url: string;
    method: string;
    headers?: Record<string, string[]>;
    body_b64?: string;
    expect_status?: number;
}
export interface CrawlConfig {
    target_url: string;
    mode: "http" | "browser";
    scope_origins: string[];
    path_prefix: string;
    max_depth: number;
    max_requests: number;
    rps: number;
    duration_sec: number;
    request_timeout_ms: number;
    max_body_bytes: number;
    respect_robots: boolean;
    user_agent?: string;
    allowed_methods: string[];
    headers: Record<string, string[]>;
    cookies: Record<string, string>;
    login: CrawlLoginStep[];
    browser_wait_ms?: number;
    browser_ready_selector?: string;
    browser_step_timeout_ms?: number;
    browser_steps?: CrawlBrowserStep[];
}
export interface CrawlJob {
    id: string;
    target_url: string;
    mode: "http" | "browser";
    status: "QUEUED" | "RUNNING" | "STOPPING" | "STOPPED" | "FINISHED" | "FAILED";
    created_at: string;
    updated_at: string;
    completed_at?: string;
    stats: { discovered: number; visited: number; requests: number; recorded: number; skipped: number; errors: number };
    recording_ids: string[] | null;
    partial: boolean;
    messages?: string[];
}
export const crawlActive = (status?: CrawlJob["status"]) =>
    status === "QUEUED" || status === "RUNNING" || status === "STOPPING";
