// Root-cause advice is independent of formal verdicts and vulnerability confidence.
export const rootCauseCategoryLabels = {
    unknown: "Unknown",
    database_error: "Database error",
    xml_processing_error: "XML processing error",
    json_processing_error: "JSON processing error",
    unhandled_exception: "Unhandled exception",
    resource_limit: "Resource limit",
    upstream_failure: "Upstream failure",
    diagnostic_disclosure: "Diagnostic disclosure",
} as const;
export interface LLMRootCause {
    schema_version: 1;
    advisory: true;
    state: "hypothesis" | "insufficient_evidence";
    category: keyof typeof rootCauseCategoryLabels;
    confidence: number;
    summary: string;
    evidence: { source: string; marker: string }[];
    limitations: string[];
}
