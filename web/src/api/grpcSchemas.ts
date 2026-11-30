import type { GRPCDetail, GRPCKind, GRPCObjectMap, GRPCOperation, GRPCPage, GRPCSchema } from "@/types/grpc";
import { grpcCampaignFields, type GRPCCampaign, type GRPCRunManifest } from "@/types/control-api.generated";
import {
    array,
    boolean,
    decoder,
    fields,
    integer,
    isObject,
    nonempty,
    nonnegative,
    nullable,
    object,
    oneOf,
    optional,
    record,
    refine,
    text,
    timestamp,
    type Check,
} from "./validation";

// Decimal seeds remain strings; bounded BigInt comparisons retain the full signed int64 range.
const seed = refine(
    text,
    (value) =>
        /^-?[0-9]{1,19}$/.test(value) &&
        BigInt(value) >= -9223372036854775808n &&
        BigInt(value) <= 9223372036854775807n,
);
const uuid = refine(text, (value) => /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i.test(value));
const run: Check<GRPCRunManifest> = object({
    id: nonempty,
    config_version: refine(integer, (value) => value > 0),
    algorithm_version: nonempty,
    seed,
    schema_digest: nonempty,
    recording_id: optional(uuid),
    operators: nullable(array(text)),
    ...fields("max_tests max_rpcs duration_sec rps confirm_runs request_messages request_bytes", integer),
    stream: boolean,
});

// Summaries, pages and operation receipts share protocol-specific nested checks.
const stats = object(
    fields("attempts headers_sent messages_sent headers_received messages_received retries_rejected", integer),
);
// Passive capture can lack a schema; known stream shapes still require one.
const shape = { method: text, schema_id: text, client_streaming: boolean, server_streaming: boolean };
const recording = refine(
    object({
        ...shape,
        id: nonempty,
        created_at: timestamp,
        streaming_shape_known: boolean,
        ...fields("request_messages response_messages request_bytes response_bytes status_code", integer),
        duration_ms: nonnegative,
        incomplete: boolean,
        redacted: boolean,
    }),
    (value) => !value.streaming_shape_known || nonempty(value.schema_id),
);
// All campaign response paths validate saved inputs and lifecycle fields, including operation results.
const campaign: Check<GRPCCampaign> = refine(
    object({
        ...grpcCampaignFields,
        id: nonempty,
        schema_id: nonempty,
        status: oneOf("CREATED", "STARTING", "RUNNING", "STOPPING", "STOPPED", "FINISHED", "FAILED", "INTERRUPTED"),
        ...fields("tests calls_issued max_rpcs findings", integer),
        stats,
        run: optional(run),
    }),
    (value) => value.run === undefined || value.run.id === value.id,
);
const finding = object({
    id: nonempty,
    campaign_id: nonempty,
    schema_id: nonempty,
    method: text,
    created_at: timestamp,
    criterion: object({
        kind: nonempty,
        status_code: optional(integer),
        ...fields("metadata_key value_digest", optional(text)),
    }),
    operator: text,
    field: optional(text),
    confirmed: boolean,
    ...fields("runs matched reproduction_calls", integer),
    reproduced: optional(nullable(boolean)),
    reproduction_stats: stats,
    evidence_truncated: boolean,
    classification: text,
    redacted: boolean,
});
const objects: { [K in GRPCKind]: Check<GRPCObjectMap[K]> } = { recording, campaign, finding };
export const readGRPCObject = <K extends GRPCKind>(kind: K) => decoder<GRPCObjectMap[K]>(`gRPC ${kind}`, objects[kind]);
export const readGRPCPage = <K extends GRPCKind>(kind: K) =>
    decoder<GRPCPage<GRPCObjectMap[K]>>(
        `gRPC ${kind} page`,
        object({ items: array(objects[kind]), limit: integer, offset: integer, redacted: boolean }),
    );
const schema = object({
    id: nonempty,
    digest: nonempty,
    created_at: timestamp,
    entrypoints: array(text),
    file_count: integer,
    method_count: integer,
    methods: array(
        object({
            path: text,
            input_type: text,
            output_type: text,
            client_streaming: boolean,
            server_streaming: boolean,
        }),
    ),
    next_offset: optional(integer),
});
export const readGRPCSchema = decoder<GRPCSchema>("gRPC schema", schema);
export const readGRPCImport = decoder<{ created: boolean; schema: GRPCSchema }>(
    "gRPC schema import",
    object({ created: boolean, schema }),
);
const replay = object({
    ...shape,
    schema_id: nonempty,
    ...fields("status_code request_bytes response_bytes request_messages response_messages", integer),
    status_name: text,
    duration_ms: nonnegative,
    queue_wait_ms: nonnegative,
    response_decode_error: boolean,
    failure_code: optional(text),
    stats,
    redacted: boolean,
    recording_id: optional(text),
    response_limit: boolean,
});
// The durable stop control has its own identity and never supplies campaign state.
const runControl = object({
    id: uuid,
    kind: oneOf("grpc"),
    resource_id: uuid,
    run_id: uuid,
    requested: boolean,
    closed: boolean,
    created_at: timestamp,
});
const result = (value: unknown): value is NonNullable<GRPCOperation["result"]> => {
    if (!isObject(value)) return false;
    if ("requested" in value || "closed" in value) return runControl(value);
    if ("status_code" in value) return replay(value);
    if ("status" in value) return campaign(value);
    if ("method_count" in value) return object({ schema_id: nonempty, method_count: integer, created: boolean })(value);
    return object({ reproduced: boolean })(value);
};
export const readGRPCOperation = decoder<GRPCOperation>(
    "gRPC operation",
    refine(
        object({
            id: nonempty,
            kind: nonempty,
            status: oneOf("QUEUED", "RUNNING", "COMPLETED", "FAILED", "INTERRUPTED"),
            resource_id: optional(text),
            run_id: optional(uuid),
            error_code: optional(text),
            result: optional(result),
            created_at: timestamp,
            updated_at: timestamp,
        }),
        (value) => {
            if (!value.result || !("requested" in value.result)) return true;
            const control = value.result;
            return (
                value.kind === "stop_grpc_campaign" &&
                value.status === "COMPLETED" &&
                value.id === control.id &&
                value.resource_id === control.resource_id &&
                value.run_id === control.run_id &&
                control.resource_id === control.run_id
            );
        },
    ),
);

// Private message JSON is deliberately opaque; its envelope and metadata remain checked.
const message = object({ index: integer, bytes: integer, truncated: boolean, unavailable: optional(text) });
const headers = record(array(text));
export const readGRPCDetail = decoder<GRPCDetail>(
    "gRPC detail",
    refine(
        object({
            id: nonempty,
            kind: oneOf("recording", "finding"),
            redacted: boolean,
            incomplete: boolean,
            exchange: object({
                ...shape,
                status_code: integer,
                status_message: optional(text),
                status_details_bytes: integer,
                duration_ms: nonnegative,
                request_metadata: headers,
                response_headers: headers,
                response_trailers: headers,
                requests: array(message),
                responses: array(message),
                request_count: integer,
                response_count: integer,
                truncated: boolean,
            }),
        }),
        (value) => value.kind === "recording" || nonempty(value.exchange.schema_id),
    ),
);
