import { useEffect, useRef, useState } from "react";
import { Link } from "react-router-dom";
import { ActionError } from "@/components/ActionError";
import { useGRPCAction, useGRPCSchema } from "@/hooks/grpc";
import type { GRPCCampaignInput, GRPCReplayInput } from "@/types/grpc";
import {
    grpcBytes,
    grpcIDPattern,
    grpcMetadata,
    grpcShape,
    validateGRPCID,
    validateGRPCJSON,
    validateGRPCTarget,
    validateGRPCTLS,
} from "@/utils/grpc";
import { emptyGRPCConnection, GRPCConnectionFields } from "./GRPCConnectionFields";
import { GRPCActionFeedback } from "./GRPCShared";

const operators = [
    "field_removal",
    "numeric_boundary",
    "oversized_string",
    "type_substitution",
    "unknown_field",
    "invalid_wire_type",
];
const campaignLimits = [
    ["max_tests", "Maximum mutation tests", 1, 1000, 100],
    ["max_rpcs", "Maximum RPC calls", 3, 10000, 1000],
    ["duration_sec", "Campaign duration (seconds)", 1, 600, 300],
    ["rps", "RPC calls per second", 1, 1000, 10],
    ["confirm_runs", "Confirmation runs", 3, 10, 3],
] as const;

// Replay and campaigns share bounded request drafts, without reconstructing private summaries.
export function GRPCRequestForm({
    campaign = false,
    initialSchema = "",
    initialMethod = "",
    recordingID = "",
}: {
    campaign?: boolean;
    initialSchema?: string;
    initialMethod?: string;
    recordingID?: string;
}) {
    const action = useGRPCAction("keyed", campaign ? "new-campaign" : "manual-replay");
    const [connection, setConnection] = useState(emptyGRPCConnection);
    const [schemaID, setSchemaID] = useState(initialSchema);
    const [loadedSchema, setLoadedSchema] = useState(initialSchema);
    const schema = useGRPCSchema(loadedSchema);
    const methods = schema.data?.pages.flatMap((page) => page.methods) ?? [];
    const [method, setMethod] = useState(initialMethod);
    const [shape, setShape] = useState("unary");
    const shapeTouched = useRef(false);
    const [messages, setMessages] = useState(["{}"]);
    const [record, setRecord] = useState(true);
    const [responseLimit, setResponseLimit] = useState(1048576);
    const [maxMessages, setMaxMessages] = useState(32);
    const [maxTotalBytes, setMaxTotalBytes] = useState(4194304);
    const [limits, setLimits] = useState<Record<string, number>>(() =>
        Object.fromEntries(campaignLimits.map(([key, , , , value]) => [key, value])),
    );
    const [chosen, setChosen] = useState([...operators]);
    const [seed, setSeed] = useState(0);
    const [error, setError] = useState<Error | null>(null);
    const clientStream = shape === "client" || shape === "bidi";
    const selected = methods.find((value) => value.path === method);
    const schemaShape = selected
        ? selected.client_streaming
            ? selected.server_streaming
                ? "bidi"
                : "client"
            : selected.server_streaming
              ? "server"
              : "unary"
        : undefined;
    // Paging other methods must not reset the selected method's draft or manual override.
    useEffect(() => {
        if (schemaShape && !shapeTouched.current) {
            setShape(schemaShape);
            if (schemaShape === "unary" || schemaShape === "server")
                setMessages((previous) => (previous.length === 1 ? previous : [previous[0] ?? "{}"]));
        }
    }, [method, loadedSchema, schemaShape]);
    const selectMethod = (path: string) => {
        shapeTouched.current = false;
        setMethod(path);
    };
    const submit = async (event: React.FormEvent) => {
        event.preventDefault();
        if (action.locked) return;
        setError(null);
        try {
            if (recordingID) validateGRPCID(recordingID, "Recording ID");
            if (schemaID || !recordingID) validateGRPCID(schemaID, "Schema ID");
            if (connection.target || !recordingID) validateGRPCTarget(connection.target);
            validateGRPCTLS(connection.tls, connection.target);
            const request: GRPCReplayInput = {
                schema_id: schemaID,
                method: recordingID ? "" : method,
                target_url: connection.target,
                tls: connection.tls,
                timeout_ms: connection.timeout,
            };
            if (!recordingID) {
                if (!/^\/[A-Za-z0-9_.]+\/[A-Za-z0-9_.]+$/.test(method) || grpcBytes(method) > 512)
                    throw new Error("Method must be a /package.Service/Method path within 512 bytes.");
                if (!clientStream && messages.length !== 1)
                    throw new Error("Unary and server-streaming RPCs need one input message.");
                if (campaign && !messages.length) throw new Error("A campaign requires at least one seed message.");
                if (clientStream && messages.length > maxMessages)
                    throw new Error("Input message count exceeds the configured stream limit.");
                messages.forEach(validateGRPCJSON);
                if (messages.reduce((sum, message) => sum + grpcBytes(message), 0) > 4194304)
                    throw new Error("Combined input JSON exceeds 4 MiB.");
                request.metadata = grpcMetadata(connection.metadata);
                request.max_response_bytes = responseLimit;
                if (shape === "unary") request.request_json = messages[0];
                else {
                    request.stream = true;
                    request.messages = messages.map((request_json) => ({ request_json }));
                    request.max_messages = maxMessages;
                    request.max_total_bytes = maxTotalBytes;
                }
            }
            let accepted: boolean;
            if (campaign) {
                if (!chosen.length) throw new Error("Select at least one mutation operator.");
                const config: GRPCCampaignInput = {
                    request,
                    ...(recordingID ? { recording_id: recordingID } : {}),
                    max_tests: limits.max_tests!,
                    max_rpcs: limits.max_rpcs!,
                    duration_sec: limits.duration_sec!,
                    rps: limits.rps!,
                    confirm_runs: limits.confirm_runs!,
                    seed,
                    operators: chosen,
                };
                accepted = await action.run("/grpc/campaigns", { config });
            } else accepted = await action.run("/grpc/replay", { request, record });
            if (accepted) {
                setConnection((previous) => ({ ...previous, metadata: "{}", tls: {} }));
                setMessages(["{}"]);
            }
        } catch (cause) {
            setError(cause instanceof Error ? cause : new Error("Check gRPC request settings."));
        }
    };
    return (
        <div className="space-y-4 min-w-0">
            <form
                autoComplete="off"
                className="space-y-4 min-w-0"
                onInvalidCapture={(event) => (event.target as Element).closest("details")?.setAttribute("open", "")}
                onSubmit={(event) => {
                    void submit(event);
                }}
            >
                <ActionError error={error} action="Check gRPC settings" />
                <fieldset disabled={action.locked} className="min-w-0 space-y-4">
                    {recordingID && (
                        <div className="border border-base-300 rounded-box p-3 text-sm space-y-2">
                            <p className="break-all">
                                Saved recording:{" "}
                                <Link className="link" to={`/grpc/recordings/${recordingID}`}>
                                    {recordingID}
                                </Link>
                            </p>
                            <p>
                                The server uses its private messages and metadata. Preview values are never copied into
                                the campaign. Leave the target override blank to use the recorded destination.
                            </p>
                        </div>
                    )}
                    <div className="flex gap-2 items-end flex-wrap">
                        <label className="text-sm grow min-w-0">
                            {recordingID ? "Schema override (optional)" : "Schema ID"}
                            <input
                                aria-label="gRPC schema ID"
                                className="input w-full font-mono text-xs"
                                required={!recordingID}
                                pattern={grpcIDPattern}
                                value={schemaID}
                                onChange={(event) => {
                                    shapeTouched.current = false;
                                    setSchemaID(event.target.value);
                                    setLoadedSchema("");
                                    setMethod("");
                                }}
                            />
                        </label>
                        {!recordingID && (
                            <button
                                type="button"
                                className="btn btn-sm"
                                onClick={() => {
                                    try {
                                        validateGRPCID(schemaID, "Schema ID");
                                        setLoadedSchema(schemaID);
                                        setError(null);
                                    } catch (cause) {
                                        setError(cause as Error);
                                    }
                                }}
                            >
                                Load schema methods
                            </button>
                        )}
                    </div>
                    {!recordingID && (
                        <>
                            <ActionError error={schema.error} action="Could not load schema methods" />
                            {methods.length > 0 && (
                                <label className="block text-sm">
                                    Select schema method
                                    <select
                                        aria-label="Select gRPC schema method"
                                        className="select w-full"
                                        value={methods.some((value) => value.path === method) ? method : ""}
                                        onChange={(event) => selectMethod(event.target.value)}
                                    >
                                        <option value="">Choose a method</option>
                                        {methods.map((value) => (
                                            <option key={value.path} value={value.path}>
                                                {value.path} · {grpcShape(value)}
                                            </option>
                                        ))}
                                    </select>
                                </label>
                            )}
                            {schema.hasNextPage && (
                                <button
                                    type="button"
                                    className="btn btn-sm"
                                    disabled={schema.isFetchingNextPage}
                                    onClick={() => {
                                        void schema.fetchNextPage();
                                    }}
                                >
                                    Load more schema methods
                                </button>
                            )}
                            <label className="block text-sm">
                                Method path
                                <input
                                    aria-label="gRPC method path"
                                    className="input w-full font-mono text-xs"
                                    required
                                    maxLength={512}
                                    placeholder="/package.Service/Method"
                                    value={method}
                                    onChange={(event) => selectMethod(event.target.value)}
                                />
                            </label>
                            <label className="block text-sm">
                                Call type
                                <select
                                    aria-label="gRPC call type"
                                    className="select w-full"
                                    value={shape}
                                    onChange={(event) => {
                                        const next = event.target.value;
                                        shapeTouched.current = true;
                                        setShape(next);
                                        if (next === "unary" || next === "server")
                                            setMessages((previous) => [previous[0] ?? "{}"]);
                                    }}
                                >
                                    <option value="unary">Unary</option>
                                    <option value="server">Server stream</option>
                                    <option value="client">Client stream</option>
                                    <option value="bidi">Bidirectional stream</option>
                                </select>
                            </label>
                            <p className="text-xs opacity-70">
                                Method types come from the schema; a manually chosen incompatible call type is rejected
                                by the server. Streaming uses a finite ordered input sequence, with no interactive or
                                unbounded stream.
                            </p>
                        </>
                    )}
                    <GRPCConnectionFields
                        value={connection}
                        onChange={setConnection}
                        optionalTarget={!!recordingID}
                        metadata={!recordingID}
                    />
                    {!recordingID && (
                        <>
                            <fieldset className="space-y-3 min-w-0">
                                <legend className="font-semibold text-sm">Protobuf JSON input</legend>
                                <p className="text-xs opacity-70">
                                    Up to 256 KiB per JSON message, 32 messages and 4 MiB of combined input. Values
                                    remain in this page's memory and clear after operation acceptance.
                                </p>
                                {messages.map((value, index) => (
                                    <div key={index} className="space-y-1">
                                        <label className="block text-sm">
                                            Message {index + 1}
                                            <textarea
                                                aria-label={`gRPC request message ${index + 1}`}
                                                rows={5}
                                                spellCheck={false}
                                                className="textarea w-full font-mono text-xs"
                                                value={value}
                                                onChange={(event) =>
                                                    setMessages((previous) =>
                                                        previous.map((item, i) =>
                                                            i === index ? event.target.value : item,
                                                        ),
                                                    )
                                                }
                                            />
                                        </label>
                                        {clientStream && (
                                            <button
                                                type="button"
                                                className="btn btn-xs"
                                                onClick={() =>
                                                    setMessages((previous) => previous.filter((_, i) => i !== index))
                                                }
                                            >
                                                Remove message {index + 1}
                                            </button>
                                        )}
                                    </div>
                                ))}
                                {!messages.length && (
                                    <p role="status" className="text-sm">
                                        An empty client input stream will be sent.
                                    </p>
                                )}
                                {clientStream && (
                                    <button
                                        type="button"
                                        className="btn btn-sm"
                                        disabled={messages.length >= 32}
                                        onClick={() => setMessages((previous) => [...previous, "{}"])}
                                    >
                                        Add input message
                                    </button>
                                )}
                            </fieldset>
                            <label className="block text-sm">
                                Maximum response bytes
                                <input
                                    aria-label="gRPC maximum response bytes"
                                    className="input input-sm w-full"
                                    type="number"
                                    required
                                    min={1}
                                    max={1048576}
                                    value={responseLimit}
                                    onChange={(event) => setResponseLimit(Number(event.target.value))}
                                />
                            </label>
                            {shape !== "unary" && (
                                <div className="grid sm:grid-cols-2 gap-3">
                                    <label className="text-sm">
                                        Stream message limit
                                        <input
                                            aria-label="gRPC stream message limit"
                                            className="input input-sm w-full"
                                            type="number"
                                            required
                                            min={1}
                                            max={32}
                                            value={maxMessages}
                                            onChange={(event) => setMaxMessages(Number(event.target.value))}
                                        />
                                    </label>
                                    <label className="text-sm">
                                        Stream byte limit
                                        <input
                                            aria-label="gRPC stream byte limit"
                                            className="input input-sm w-full"
                                            type="number"
                                            required
                                            min={1}
                                            max={4194304}
                                            value={maxTotalBytes}
                                            onChange={(event) => setMaxTotalBytes(Number(event.target.value))}
                                        />
                                    </label>
                                </div>
                            )}
                        </>
                    )}
                    {campaign ? (
                        <>
                            <div className="grid sm:grid-cols-2 lg:grid-cols-3 gap-3">
                                {campaignLimits.map(([key, label, min, max]) => (
                                    <label key={key} className="text-sm">
                                        {label}
                                        <input
                                            aria-label={label}
                                            className="input input-sm w-full"
                                            type="number"
                                            required
                                            min={min}
                                            max={max}
                                            value={limits[key]}
                                            onChange={(event) =>
                                                setLimits((previous) => ({
                                                    ...previous,
                                                    [key]: Number(event.target.value),
                                                }))
                                            }
                                        />
                                    </label>
                                ))}
                                <label className="text-sm">
                                    Mutation seed
                                    <input
                                        aria-label="gRPC mutation seed"
                                        className="input input-sm w-full"
                                        type="number"
                                        required
                                        min={-2147483648}
                                        max={2147483647}
                                        value={seed}
                                        onChange={(event) => setSeed(Number(event.target.value))}
                                    />
                                </label>
                            </div>
                            <p className="text-xs opacity-70">
                                The RPC budget includes baselines, candidates and confirmation controls. A mutation test
                                may be skipped when its operator does not apply. Confirmed protocol anomalies do not
                                prove a vulnerability.
                            </p>
                            <fieldset className="space-y-2">
                                <legend className="font-semibold text-sm">Mutation operators</legend>
                                {operators.map((operator) => (
                                    <label key={operator} className="flex gap-2 text-sm items-center">
                                        <input
                                            type="checkbox"
                                            className="checkbox checkbox-sm"
                                            checked={chosen.includes(operator)}
                                            onChange={(event) =>
                                                setChosen((previous) =>
                                                    event.target.checked
                                                        ? [...previous, operator]
                                                        : previous.filter((value) => value !== operator),
                                                )
                                            }
                                        />
                                        {operator.replace(/_/g, " ")}
                                    </label>
                                ))}
                            </fieldset>
                        </>
                    ) : (
                        <label className="flex items-center gap-2 text-sm">
                            <input
                                className="checkbox checkbox-sm"
                                type="checkbox"
                                checked={record}
                                onChange={(event) => setRecord(event.target.checked)}
                            />
                            Save the replay as a gRPC recording
                        </label>
                    )}
                    <button type="submit" className="btn btn-primary" disabled={action.locked}>
                        {action.pending ? "Submitting…" : campaign ? "Start gRPC campaign" : "Replay gRPC request"}
                    </button>
                </fieldset>
            </form>
            <GRPCActionFeedback action={action} />
        </div>
    );
}
