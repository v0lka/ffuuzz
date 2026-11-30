import { isReproductionResult, type ReproductionResult } from "@/types/control-api.generated";

export const MAX_REPRODUCTION_SAMPLES = 60;
const identifier = (value: string) => /^[a-z_]{1,64}$/.test(value);

// Generated shape checks are supplemented by bounded controlled-replay counters.
export function validReproductionResult(value: unknown): value is ReproductionResult {
    if (!isReproductionResult(value)) return false;
    if (
        !identifier(value.verdict) ||
        value.runs < 1 ||
        value.runs > 20 ||
        value.completed_runs < 0 ||
        value.completed_runs > value.runs ||
        value.matched_runs < 0 ||
        value.matched_runs > value.completed_runs ||
        value.healthy_controls < 0 ||
        value.healthy_controls > value.runs * 2 ||
        (value.error_code !== undefined && !/^[A-Z][A-Z0-9_]{0,63}$/.test(value.error_code))
    )
        return false;
    const samples = value.samples ?? [];
    return (
        samples.length <= MAX_REPRODUCTION_SAMPLES &&
        samples.length <= value.runs * 3 &&
        samples.every(
            (sample) =>
                sample.run >= 1 &&
                sample.run <= value.runs &&
                sample.observed_ms >= 0 &&
                identifier(sample.role) &&
                identifier(sample.outcome) &&
                (sample.http_status === undefined ||
                    sample.http_status === 0 ||
                    (sample.http_status >= 100 && sample.http_status <= 599)) &&
                (sample.body_sha256 === undefined || /^[a-f\d]{64}$/i.test(sample.body_sha256)),
        )
    );
}

// The latest attempt exposes measurements only, never unknown diagnostic payloads.
export function readReproductionResult(value: unknown): ReproductionResult {
    if (!validReproductionResult(value)) throw new Error("The server returned invalid reproduction measurements.");
    const { verdict, runs, completed_runs, matched_runs, healthy_controls, error_code } = value;
    return {
        verdict,
        runs,
        completed_runs,
        matched_runs,
        healthy_controls,
        ...(error_code !== undefined ? { error_code } : {}),
        ...(value.samples
            ? {
                  samples: value.samples.map(
                      ({ run, role, outcome, http_status, observed_ms, body_sha256, matched }) => ({
                          run,
                          role,
                          outcome,
                          observed_ms,
                          ...(http_status !== undefined ? { http_status } : {}),
                          ...(body_sha256 !== undefined ? { body_sha256 } : {}),
                          ...(matched !== undefined ? { matched } : {}),
                      }),
                  ),
              }
            : {}),
    };
}
