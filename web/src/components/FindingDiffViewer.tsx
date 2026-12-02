import { useMemo } from "react";
import type { ArtifactPayload, Finding } from "@/types/api";
import { buildFindingComparison } from "@/utils/findingComparison";
import { SideBySideDiff } from "./SideBySideDiff";

export function FindingDiffViewer({ finding, artifact }: { finding: Finding; artifact: ArtifactPayload }) {
    const data = useMemo(() => buildFindingComparison(finding, artifact), [finding, artifact]);
    return (
        <section aria-label="Request and response comparison" className="space-y-4">
            <h3 className="font-semibold text-lg">Request / response diff</h3>
            <p className="text-xs opacity-70">
                Artifact-local comparison of the original seed capture and matched candidate. HTTP body text is shown as
                captured, without JSON normalization. Large previews are bounded to 32,768 characters and 240 lines per
                side.
            </p>
            <ul aria-label="Comparison limitations" className="list-disc pl-5 space-y-1 text-xs text-warning">
                {data.limitations.map((text) => (
                    <li key={text}>{text}</li>
                ))}
            </ul>
            <SideBySideDiff
                title="Request line and headers"
                original={data.originalRequest?.metadata}
                candidate={data.candidateRequest?.metadata}
            />
            <SideBySideDiff
                title="Request body"
                original={data.originalRequest?.body}
                candidate={data.candidateRequest?.body}
            />
            <SideBySideDiff
                title="Response status and headers"
                original={data.originalResponse?.metadata}
                candidate={data.candidateResponse?.metadata}
                originalLabel="Original historical response"
                candidateLabel="Candidate response"
            />
            <SideBySideDiff
                title="Response body"
                original={data.originalResponse?.body}
                candidate={data.candidateResponse?.body}
                originalLabel="Original historical response"
                candidateLabel="Candidate response"
            />
        </section>
    );
}
