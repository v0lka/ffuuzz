import { useEffect, useRef, useState } from "react";
import { getGRPCDetail } from "@/api/grpc";
import { useAPIAccessRevision } from "@/api/access";
import { ActionError } from "@/components/ActionError";
import type { GRPCDetail, GRPCMessageDetail } from "@/types/grpc";
import { grpcShape, grpcStatus } from "@/utils/grpc";

// Unavailable protobuf data remains explicit instead of becoming an invented empty object.
const reasons: Record<string, string> = {
    schema_unavailable: "The protobuf schema is unavailable.",
    incomplete_message: "The recorded message is incomplete.",
    message_limit: "Message exceeds the decoding limit.",
    invalid_protobuf: "Invalid protobuf wire data.",
    json_unavailable: "Protobuf JSON could not be generated.",
    preview_limit: "JSON exceeds the preview budget.",
};
function Messages({ title, values, total }: { title: string; values: GRPCMessageDetail[]; total: number }) {
    return (
        <section aria-label={title} className="space-y-3 min-w-0">
            <h4 className="font-semibold text-sm">
                {title} · showing {values.length} of {total}
            </h4>
            {!values.length && <p className="text-sm opacity-70">No messages are included in this preview.</p>}
            {values.map((message) => (
                <article key={message.index} className="border border-base-300 rounded-box p-3 space-y-2 min-w-0">
                    <p className="text-xs">
                        Message {message.index + 1} · {message.bytes} bytes{message.truncated ? " · truncated" : ""}
                    </p>
                    {message.unavailable ? (
                        <p role="status" className="text-warning text-sm">
                            JSON unavailable:{" "}
                            {reasons[message.unavailable] ?? "The server could not preview this message."}
                        </p>
                    ) : "json" in message ? (
                        <pre className="bg-base-200 p-3 rounded text-xs overflow-auto max-h-72">
                            <code>{JSON.stringify(message.json, null, 2)}</code>
                        </pre>
                    ) : (
                        <p className="text-sm">JSON unavailable: no preview was returned.</p>
                    )}
                </article>
            ))}
        </section>
    );
}
function Metadata({ title, values }: { title: string; values: Record<string, string[]> }) {
    return (
        <details className="border border-base-300 rounded-box p-3 min-w-0">
            <summary className="cursor-pointer font-semibold text-sm">{title}</summary>
            <dl className="space-y-2 mt-3 text-xs">
                {Object.entries(values ?? {}).map(([key, items]) => (
                    <div key={key}>
                        <dt className="font-mono break-all">{key}</dt>
                        <dd className="font-mono whitespace-pre-wrap break-all">{items.join("\n")}</dd>
                    </div>
                ))}
                {!Object.keys(values ?? {}).length && <p>No metadata included.</p>}
            </dl>
        </details>
    );
}

// A new access context requires a fresh, explicit preview.
export function GRPCDetailViewer({ kind, id }: { kind: "recording" | "finding"; id: string }) {
    const revision = useAPIAccessRevision();
    return <DetailContent key={`${kind}:${id}:${revision}`} kind={kind} id={id} />;
}
function DetailContent({ kind, id }: { kind: "recording" | "finding"; id: string }) {
    const [base, setBase] = useState<GRPCDetail>();
    const [raw, setRaw] = useState<GRPCDetail>();
    const [pending, setPending] = useState(false);
    const [error, setError] = useState<Error | null>(null);
    const controller = useRef<AbortController | undefined>(undefined);
    const sequence = useRef(0);
    const load = async (showValues: boolean) => {
        if (pending) return;
        const current = ++sequence.current;
        controller.current?.abort();
        controller.current = new AbortController();
        setPending(true);
        setError(null);
        try {
            const detail = await getGRPCDetail(kind, id, showValues, controller.current.signal);
            if (current === sequence.current) {
                if (showValues) setRaw(detail);
                else setBase(detail);
            }
        } catch (cause) {
            if (current === sequence.current && !controller.current.signal.aborted)
                setError(cause instanceof Error ? cause : new Error("Could not load gRPC detail."));
        } finally {
            if (current === sequence.current) setPending(false);
        }
    };
    useEffect(
        () => () => {
            sequence.current++;
            controller.current?.abort();
        },
        [],
    );
    const data = raw ?? base;
    return (
        <section aria-label="gRPC message details" className="border border-base-300 rounded-box p-4 space-y-4 min-w-0">
            <h3 className="font-semibold">Messages, metadata and status</h3>
            <p className="text-xs opacity-70">
                Explicit preview: at most 8 messages per direction and 64 KiB of JSON in total. Metadata and individual
                messages have additional limits. Preview data cannot be used as an exact replay request.
            </p>
            {kind === "finding" && (
                <p className="text-sm">Captured candidate evidence only. A paired control response was not saved.</p>
            )}
            {!base ? (
                <button
                    type="button"
                    className="btn btn-sm"
                    disabled={pending}
                    onClick={() => {
                        void load(false);
                    }}
                >
                    Open message details
                </button>
            ) : (
                <div className="flex gap-2 flex-wrap items-center">
                    <span className={`badge ${data?.redacted ? "badge-ghost" : "badge-warning"}`}>
                        {data?.redacted ? "Values redacted" : "Private values visible"}
                    </span>
                    {raw ? (
                        <button
                            type="button"
                            className="btn btn-sm"
                            onClick={() => {
                                sequence.current++;
                                controller.current?.abort();
                                setRaw(undefined);
                                setPending(false);
                                setError(null);
                            }}
                        >
                            Hide values
                        </button>
                    ) : (
                        <button
                            type="button"
                            className="btn btn-warning btn-sm"
                            disabled={pending}
                            onClick={() => {
                                void load(true);
                            }}
                        >
                            Show values (may contain secrets)
                        </button>
                    )}
                </div>
            )}
            {base && !raw && (
                <p className="text-xs opacity-70">
                    Showing values can reveal protobuf data, metadata and status text containing credentials or private
                    information. The choice applies only to this open card.
                </p>
            )}
            {pending && (
                <p role="status" className="text-sm">
                    Loading bounded preview…
                </p>
            )}
            <ActionError error={error} action="Could not load gRPC detail" />
            {data && (
                <div className="space-y-4 min-w-0">
                    <p className="text-sm break-all">
                        {data.exchange.method} ·{" "}
                        {data.exchange.schema_id
                            ? grpcShape(data.exchange)
                            : "Stream shape unavailable without a schema"}{" "}
                        · {grpcStatus(data.exchange.status_code)}
                    </p>
                    {(data.incomplete || data.exchange.truncated) && (
                        <p role="status" className="text-warning font-semibold text-sm">
                            {data.incomplete ? "Recording or evidence is incomplete. " : ""}
                            {data.exchange.truncated
                                ? "Preview is truncated; omitted content is unavailable here."
                                : ""}
                        </p>
                    )}
                    {data.exchange.status_message && (
                        <p className="text-sm whitespace-pre-wrap break-all">
                            Status message: {data.exchange.status_message}
                        </p>
                    )}
                    <p className="text-xs opacity-70">
                        Duration: {data.exchange.duration_ms} ms · Status details: {data.exchange.status_details_bytes}{" "}
                        bytes (not decoded).
                    </p>
                    <div className="grid xl:grid-cols-2 gap-4 min-w-0">
                        <Messages
                            title="Request messages"
                            values={data.exchange.requests ?? []}
                            total={data.exchange.request_count}
                        />
                        <Messages
                            title="Response messages"
                            values={data.exchange.responses ?? []}
                            total={data.exchange.response_count}
                        />
                    </div>
                    <Metadata title="Request metadata" values={data.exchange.request_metadata} />
                    <Metadata title="Response headers" values={data.exchange.response_headers} />
                    <Metadata title="Response trailers" values={data.exchange.response_trailers} />
                </div>
            )}
        </section>
    );
}
