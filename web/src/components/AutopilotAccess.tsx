import type { ReactNode } from "react";
import { Link } from "react-router-dom";
import { useRuntimeSettings } from "@/hooks/queries";

// The startup snapshot is authoritative. Do not mount task observers or command
// forms until this process confirms that the workspace is enabled.
export function AutopilotAccess({ children }: { children: ReactNode }) {
    const runtime = useRuntimeSettings();
    if (runtime.isPending) return <p role="status">Checking Autopilot availability…</p>;
    if (runtime.error)
        return (
            <section className="space-y-3">
                <h1 className="text-2xl font-bold">Autopilot</h1>
                <p role="alert">Autopilot availability could not be checked. Your manual workflows remain available.</p>
                <button
                    className="btn btn-sm"
                    disabled={runtime.isFetching}
                    onClick={() => {
                        void runtime.refetch();
                    }}
                >
                    Retry availability
                </button>
            </section>
        );
    const field = runtime.data?.fields?.autopilot_enabled;
    if (!field || field.redacted || field.effective !== "true")
        return (
            <section aria-label="Autopilot disabled" className="max-w-3xl space-y-4">
                <h1 className="text-2xl font-bold">Autopilot is turned off</h1>
                <p>
                    The running server has not enabled the Autopilot workspace. Your manual campaigns, recordings and
                    findings remain available.
                </p>
                <p>
                    Set <code>FFUUZZ_AUTOPILOT_ENABLED=true</code> in the server environment or its configuration file,
                    then restart FFUUZZ. A startup flag takes precedence over this setting. Use{" "}
                    <code>-autopilot-enabled</code> to enable it from the CLI.
                </p>
                <p className="text-sm opacity-70">
                    After enabling, each task still needs selected inputs, scope, budgets and your Start approval.
                    Restarting does not resume saved tasks.
                </p>
                <Link className="link" to="/config">
                    View running configuration
                </Link>
            </section>
        );
    return children;
}
