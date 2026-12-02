import type { CrawlConfig, CrawlJob } from "@/types/crawl";
import type { Operation } from "@/types/control-api.generated";

export const crawlId = "11111111-1111-4111-8111-111111111111";
export const crawlOperation: Operation = { id: "crawl-operation", kind: "start_crawl", status: "COMPLETED", resource_id: crawlId, created_at: "2026-10-22T10:00:00Z", updated_at: "2026-10-22T10:00:00Z" };
export const crawlJob: CrawlJob = { id: crawlId, target_url: "http://target.test/", mode: "http", status: "RUNNING", created_at: crawlOperation.created_at, updated_at: crawlOperation.updated_at, stats: { requests: 2, discovered: 1, visited: 1, recorded: 1, skipped: 0, errors: 0 }, recording_ids: ["recording-1"], partial: false };
export const crawlConfig: CrawlConfig = { target_url: crawlJob.target_url, mode: "http", scope_origins: [], path_prefix: "/", max_depth: 3, max_requests: 1000, rps: 5, duration_sec: 300, request_timeout_ms: 10000, max_body_bytes: 1048576, respect_robots: true, allowed_methods: ["GET", "HEAD"], headers: {}, cookies: {}, login: [] };
