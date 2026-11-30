import type * as ControlAPI from "./control-api.generated";

// Cluster runs are immutable observations over this campaign's findings.
export interface ResponseClusterInput {
    finding_ids?: string[];
    clusters?: number;
    seed?: number;
}
export type ResponseCluster = ControlAPI.ResponseCluster;
export type ResponseClusterLimits = ControlAPI.ResponseClusterLimits;
// Saved runs predating limit receipts stay readable; nil lists are normalized.
export type ResponseClusterRunView = Omit<
    ControlAPI.ResponseClusterRun,
    "status" | "clusters" | "limitations" | "limits"
> & {
    status: "completed" | "insufficient_data";
    clusters: ResponseCluster[];
    limitations: string[];
    limits?: ResponseClusterLimits;
};
export type ResponseClusterRun = ResponseClusterRunView;
export type ResponseClusterState =
    | "clustered"
    | "missing"
    | "unsupported"
    | "truncated"
    | "insufficient_data"
    | "unavailable";
export type ResponseClusterItemView = Omit<ControlAPI.ResponseClusterItem, "state" | "captured_bytes"> & {
    state: ResponseClusterState;
    captured_bytes?: number;
};
export type ResponseClusterItem = ResponseClusterItemView;
