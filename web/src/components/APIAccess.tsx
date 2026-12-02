import { useState } from "react";
import { useQueryClient, type QueryFilters } from "@tanstack/react-query";
import { getAPIToken, isAPIAuthRequired, setAPIToken, useAPIAuthRequired, useAPIToken } from "@/api/access";
import { isDesktop } from "@/desktop";
import { dismissNotifications } from "@/utils/notifications";

// Command attempts retain their keys, frozen inputs and receipts through reauthentication.
const protectedReads: QueryFilters = { predicate: ({ queryKey: [domain] }) => domain !== "local-command" };

export function APIAccess() {
    const required = useAPIAuthRequired();
    const token = useAPIToken();
    const [expanded, setExpanded] = useState(false);
    const [value, setValue] = useState("");
    const [error, setError] = useState("");
    const [pending, setPending] = useState(false);
    const qc = useQueryClient();

    const apply = async (e: React.FormEvent) => {
        e.preventDefault();
        setPending(true);
        setError("");
        try {
            // Verify before replacing the current credential; never send it in a URL.
            const next = value.trim();
            const res = await fetch("/healthz", { headers: next ? { Authorization: `Bearer ${next}` } : {} });
            if (!res.ok)
                throw new Error(
                    res.status === 401 ? "The API token was not accepted." : `Access check failed (${res.status}).`,
                );
            if (isAPIAuthRequired() || next !== getAPIToken()) {
                await qc.cancelQueries(protectedReads);
                dismissNotifications();
                setAPIToken(next);
                // Reset synchronously before React can show the workspace with the new credential.
                void qc.resetQueries(protectedReads);
            } else {
                void qc.invalidateQueries(protectedReads);
            }
            setValue("");
            setExpanded(false);
        } catch (err) {
            setError(err instanceof Error ? err.message : "Could not check API access.");
        } finally {
            setPending(false);
        }
    };

    if (isDesktop())
        return <span className="ff-api-access text-xs opacity-70">Local connection managed by FFUUZZ</span>;

    return (
        <div className="ff-api-access text-sm">
            <button
                className={`btn btn-sm ${required ? "btn-warning" : "btn-ghost"}`}
                onClick={() => setExpanded(!expanded)}
                aria-expanded={expanded || required}
            >
                {required ? "API token required" : token ? "API access: token set" : "API access"}
            </button>
            {(expanded || required) && (
                <form
                    onSubmit={(e) => {
                        void apply(e);
                    }}
                    className="card bg-base-200 p-4 mt-2 space-y-3 max-w-xl"
                >
                    <p>
                        {required
                            ? "Enter the token configured for this server to continue."
                            : "Set a token for a protected API, or leave blank to use local access."}{" "}
                        The token is kept in memory until this tab reloads.
                    </p>
                    <label className="form-control">
                        API token
                        <input
                            aria-label="API token"
                            autoComplete="off"
                            type="password"
                            className="input input-bordered w-full"
                            value={value}
                            onChange={(e) => setValue(e.target.value)}
                            disabled={pending}
                        />
                    </label>
                    {error && (
                        <p role="alert" className="text-error">
                            {error}
                        </p>
                    )}
                    <button className="btn btn-primary btn-sm self-start" disabled={pending}>
                        {pending ? "Checking…" : "Check and apply"}
                    </button>
                    {getAPIToken() && <span className="text-xs opacity-60">A token is currently set.</span>}
                </form>
            )}
        </div>
    );
}
