import { decodeBodyText } from "@/utils/body";

interface Props {
    bodyB64?: string;
    truncated?: boolean;
}

export function BodyViewer({ bodyB64, truncated }: Props) {
    const decoded = bodyB64 === undefined ? undefined : decodeBodyText(bodyB64);
    // Render captured text literally; JSON conversion would alter HTTP evidence.
    return (
        <div>
            {!decoded ? (
                <span className="text-xs opacity-50">(body unavailable)</span>
            ) : decoded.state !== "text" ? (
                <span className="text-xs opacity-50">
                    {decoded.state === "binary" ? "(binary data)" : "(invalid body encoding)"}
                </span>
            ) : decoded.text === "" ? (
                <span className="text-xs opacity-50">(empty body)</span>
            ) : (
                <pre className="bg-base-300 rounded-box p-3 text-xs overflow-x-auto max-h-64 overflow-y-auto">
                    <code>{decoded.text}</code>
                </pre>
            )}
            {/* Capture truncation applies to every representation, including unavailable bytes. */}
            {truncated && <p className="text-xs text-warning mt-1">Body was truncated</p>}
        </div>
    );
}
