import { useEffect, useId, useRef, useState } from "react";
import { useInfiniteQuery, useQuery, useQueryClient } from "@tanstack/react-query";
import {
    assertCurrentAPIAccess,
    getAPIAccessRevision,
    isAPIAuthRequired,
    useAPIAccessRevision,
    useAPIAuthRequired,
} from "@/api/access";
import { ApiClientError } from "@/api/client";
import { getGRPCObject, getGRPCOperation, getGRPCSchema, listGRPC, submitGRPCAction } from "@/api/grpc";
import { grpcOperationActive, type GRPCKind, type GRPCOperation } from "@/types/grpc";

// Query keys contain only public identities and pagination, never RPC input.
export const useGRPCList = <K extends GRPCKind>(kind: K, offset: number, campaignID?: string) =>
    useQuery({
        queryKey: ["grpc", kind, "list", offset, campaignID],
        queryFn: ({ signal }) => listGRPC(kind, { limit: 20, offset, campaign_id: campaignID || undefined }, signal),
        retry: false,
        refetchInterval: (query) => (query.state.error ? false : 5000),
    });
export const useGRPCObject = <K extends GRPCKind>(kind: K, id: string) =>
    useQuery({
        queryKey: ["grpc", kind, id],
        queryFn: ({ signal }) => getGRPCObject(kind, id, signal),
        enabled: !!id,
        retry: false,
        refetchInterval: (query) =>
            kind === "campaign" &&
            (query.state.data as { status?: string } | undefined)?.status === "RUNNING" &&
            !query.state.error
                ? 1500
                : false,
    });
export const useGRPCSchema = (id: string) =>
    useInfiniteQuery({
        queryKey: ["grpc", "schema", id],
        queryFn: ({ pageParam, signal }) => getGRPCSchema(id, pageParam, signal),
        enabled: !!id,
        retry: false,
        initialPageParam: 0,
        getNextPageParam: (last) => last.next_offset,
    });
export const useGRPCOperation = (id: string, enabled = true) =>
    useQuery({
        queryKey: ["grpc", "operation", id],
        queryFn: ({ signal }) => getGRPCOperation(id, signal),
        enabled: !!id && enabled,
        retry: false,
        refetchInterval: (query) =>
            !query.state.error && grpcOperationActive(query.state.data?.status) ? 1000 : false,
    });

type GRPCActionDelivery = { identity: string; fingerprint?: string };
type GRPCActionAttempt =
    | ({ phase: "sending" | "unknown" } & GRPCActionDelivery)
    | { phase: "accepted"; operationId: string };

// Object field order is immaterial. Streams and opaque JSON strings retain their order.
function actionFingerprintInput(path: string, args: Record<string, unknown>) {
    return JSON.stringify([path, args], (_key, value: unknown) => {
        if (!value || typeof value !== "object" || Array.isArray(value)) return value;
        const fields = value as Record<string, unknown>;
        return Object.fromEntries(
            Object.keys(fields)
                .sort()
                .map((key) => [key, fields[key]]),
        );
    });
}

// A saved action retains its identity and a digest of the input across routes.
export function useGRPCAction(mode: "keyed" | "stop" = "keyed", scope?: string) {
    const qc = useQueryClient();
    const instance = useId(),
        revision = useAPIAccessRevision(),
        authRequired = useAPIAuthRequired();
    const stateKey = ["local-command", "grpc-action", scope ?? instance] as const;
    const attempt = useQuery<GRPCActionAttempt | null>({
        queryKey: stateKey,
        queryFn: () => null,
        enabled: false,
        initialData: null,
        staleTime: Infinity,
        gcTime: 300_000,
    }).data;
    const operation = useGRPCOperation(attempt?.phase === "accepted" ? attempt.operationId : "", !authRequired);
    const [receipt, setReceipt] = useState<{ revision: number; data: GRPCOperation }>();
    const [localError, setError] = useState<{ revision: number; error: Error }>();
    const signature = useRef<string | undefined>(undefined);
    const invalidated = useRef("");
    const pending = attempt?.phase === "sending",
        unknown = attempt?.phase === "unknown";
    const data = authRequired
        ? undefined
        : (operation.data ?? (receipt?.revision === revision ? receipt.data : undefined));
    const error =
        localError?.revision === revision
            ? localError.error
            : unknown
              ? new Error("The server may have accepted this action. Retry it to recover the receipt.")
              : null;
    useEffect(() => {
        if (data && !grpcOperationActive(data.status) && invalidated.current !== data.id) {
            invalidated.current = data.id;
            void qc.invalidateQueries({ queryKey: ["grpc"], predicate: (query) => query.queryKey[1] !== "operation" });
        }
    }, [data, qc]);
    const run = async (path: string, args: Record<string, unknown>) => {
        const previous = qc.getQueryData<GRPCActionAttempt | null>(stateKey);
        if (isAPIAuthRequired() || previous?.phase === "sending" || previous?.phase === "accepted") return false;
        const startedAt = getAPIAccessRevision();
        setError(undefined);
        let delivery: GRPCActionDelivery | undefined;
        let delivered = false;
        try {
            if (mode === "stop") {
                delivery = { identity: previous?.identity ?? path };
            } else {
                const input = actionFingerprintInput(path, args);
                const bytes = new TextEncoder().encode(input);
                if (bytes.byteLength > 8 * 1024 * 1024 - 256)
                    throw new Error("gRPC action exceeds the 8 MiB JSON limit.");
                const reusable = previous && (scope || signature.current === input);
                delivery = {
                    identity: reusable
                        ? previous.identity
                        : (crypto.randomUUID?.() ??
                          Array.from(crypto.getRandomValues(new Uint8Array(16)), (value) =>
                              value.toString(16).padStart(2, "0"),
                          ).join("")),
                };
                if (scope && crypto.subtle) {
                    qc.setQueryData(stateKey, { phase: "sending", ...delivery } satisfies GRPCActionAttempt);
                    const digest = await crypto.subtle.digest("SHA-256", bytes);
                    delivery.fingerprint = Array.from(new Uint8Array(digest), (value) =>
                        value.toString(16).padStart(2, "0"),
                    ).join("");
                }
                // Browsers without SubtleCrypto can verify retries only in the original form.
                if (
                    scope &&
                    previous &&
                    (previous.fingerprint ? previous.fingerprint !== delivery.fingerprint : signature.current !== input)
                ) {
                    throw new Error("Restore the original gRPC options before retrying, or prepare another action.");
                }
                if (!delivery.fingerprint) signature.current = input;
            }
            assertCurrentAPIAccess(startedAt);
            qc.setQueryData(stateKey, { phase: "sending", ...delivery } satisfies GRPCActionAttempt);
            delivered = true;
            const result = await submitGRPCAction(
                mode === "stop" ? delivery.identity : path,
                mode === "stop" ? {} : { ...args, request_key: delivery.identity },
            );
            if (!result.id)
                throw new Error(
                    mode === "stop"
                        ? "The server returned no operation ID. Retry Stop for the same campaign run."
                        : "The server returned no operation ID. Retry the unchanged action with the same request key.",
                );
            signature.current = undefined;
            qc.setQueryData(stateKey, { phase: "accepted", operationId: result.id } satisfies GRPCActionAttempt);
            if (startedAt === getAPIAccessRevision()) {
                setReceipt({ revision: startedAt, data: result });
                qc.setQueryData(["grpc", "operation", result.id], result);
            }
            return true;
        } catch (cause) {
            const rejected =
                cause instanceof ApiClientError &&
                cause.status >= 400 &&
                cause.status < 500 &&
                cause.status !== 408 &&
                cause.status !== 499;
            if (delivery) {
                const uncertain = delivered && (!scope || !rejected || previous);
                qc.setQueryData(
                    stateKey,
                    uncertain
                        ? ({ phase: "unknown", ...delivery } satisfies GRPCActionAttempt)
                        : delivered
                          ? null
                          : (previous ?? null),
                );
            }
            if (startedAt === getAPIAccessRevision())
                setError({
                    revision: startedAt,
                    error: cause instanceof Error ? cause : new Error("Could not submit the gRPC action."),
                });
            return false;
        }
    };
    const reset = () => {
        if (
            qc.getQueryData<GRPCActionAttempt | null>(stateKey)?.phase === "sending" ||
            grpcOperationActive(data?.status)
        )
            return;
        qc.setQueryData(stateKey, null);
        signature.current = undefined;
        setReceipt(undefined);
        setError(undefined);
    };
    return {
        run,
        reset,
        mode,
        scoped: !!scope,
        pending,
        unknown,
        error,
        operation: data,
        operationError: operation.error,
        fetching: operation.isFetching,
        refresh: operation.refetch,
        locked: pending || attempt?.phase === "accepted",
    };
}
