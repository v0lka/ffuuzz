import { ApiClientError } from "@/api/client";
import { ErrorAlert } from "./ErrorAlert";

// Keep actionable backend codes and request IDs visible alongside plain language.
export function ActionError({ error, action }: { error: Error | null | undefined; action: string }) {
    if (!error) return null;
    const messages: Record<string, string> = {
        INSUFFICIENT_EVIDENCE:
            "There is not enough verified evidence for analysis. Review the evidence and limitations below.",
        LLM_DISABLED: "LLM analysis is disabled. Configure and enable a provider in Configuration before retrying.",
    };
    const apiError = error instanceof ApiClientError ? error : undefined;
    const message = apiError ? `${messages[apiError.code] ?? error.message} (${apiError.code})` : error.message;
    return <ErrorAlert message={`${action}: ${message}`} requestId={apiError?.requestId} />;
}
