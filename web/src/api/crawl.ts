import { matching, readCrawl } from "./schemas";
import { API_BASE, get, post } from "./client";
import type { CrawlConfig, CrawlJob } from "@/types/crawl";
import { submitResourceCreation } from "./resourceCreation";
// Starting acknowledges a durable operation; the crawl job is loaded after completion.
export const startCrawl = (config: CrawlConfig, key: string, signal?: AbortSignal) =>
    submitResourceCreation("start_crawl", key, JSON.stringify(config), signal);
export const getCrawl = (id: string, signal?: AbortSignal): Promise<CrawlJob> =>
    get(`${API_BASE}/crawl/${encodeURIComponent(id)}/status`, undefined, signal, matching(readCrawl, "id", id));
export const stopCrawl = (id: string): Promise<CrawlJob> =>
    post(`${API_BASE}/crawl/${encodeURIComponent(id)}/stop`, undefined, matching(readCrawl, "id", id));
