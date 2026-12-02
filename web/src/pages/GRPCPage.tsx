import { useEffect, useState } from "react";
import {
    Link,
    NavLink,
    Navigate,
    Route,
    Routes,
    useLocation,
    useNavigate,
    useParams,
    useSearchParams,
} from "react-router-dom";
import { GRPCHistoryPage } from "./grpc/GRPCHistoryPage";
import { GRPCObjectPage } from "./grpc/GRPCObjectPage";
import { GRPCSchemasPage } from "./grpc/GRPCSchemasPage";
import { GRPCRequestForm } from "@/components/grpc/GRPCRequestForm";
import { GRPCOperationCard } from "@/components/grpc/GRPCShared";
import { useGRPCOperation } from "@/hooks/grpc";
import { grpcIDPattern } from "@/utils/grpc";

// Native protocol workflows share navigation while retaining separate resource identities.
function RequestPage({ campaign = false }: { campaign?: boolean }) {
    const [params] = useSearchParams();
    const schema = params.get("schema_id") ?? "";
    const recording = campaign ? (params.get("recording_id") ?? "") : "";
    const method = params.get("method") ?? "";
    return (
        <div className="space-y-6 min-w-0">
            <header className="ff-page-header">
                <div className="min-w-0">
                    <p className="ff-page-eyebrow">{campaign ? "02 / TEST · GRPC" : "01 / INPUT · GRPC"}</p>
                    <h1 className="text-2xl font-bold">{campaign ? "New gRPC campaign" : "Replay gRPC request"}</h1>
                    <p className="ff-page-intro">
                        An explicit action sends native RPC traffic to the supplied target.{" "}
                        <Link className="link" to="/grpc/schemas">
                            Import a proto schema or use reflection
                        </Link>{" "}
                        first. Accepted actions return an operation receipt; drafts containing private values are
                        cleared after acceptance.
                    </p>
                </div>
                <Link className="btn btn-sm" to={campaign ? "/grpc/campaigns" : "/grpc/recordings"}>
                    {campaign ? "All gRPC campaigns" : "All gRPC recordings"}
                </Link>
            </header>
            <div className="ff-overview-panel max-w-5xl">
                <GRPCRequestForm
                    key={`${campaign}:${schema}:${recording}:${method}`}
                    campaign={campaign}
                    initialSchema={schema}
                    initialMethod={method}
                    recordingID={recording}
                />
            </div>
        </div>
    );
}
function OperationPage() {
    const { id = "" } = useParams();
    const operation = useGRPCOperation(id);
    const [lookup, setLookup] = useState(id);
    const navigate = useNavigate();
    useEffect(() => {
        setLookup(id);
    }, [id]);
    return (
        <div className="space-y-6 min-w-0">
            <header className="ff-page-header">
                <div className="min-w-0">
                    <p className="ff-page-eyebrow">01 / INPUT · GRPC</p>
                    <h1 className="text-2xl font-bold">gRPC operation status</h1>
                    <p className="ff-page-intro">
                        Open a receipt ID after a reload to resume polling. Checking status sends no target traffic.
                    </p>
                </div>
            </header>
            <section aria-label="Open gRPC operation" className="ff-lookup-panel">
                <form
                    className="flex gap-2 items-end flex-wrap w-full"
                    onSubmit={(event) => {
                        event.preventDefault();
                        navigate(`/grpc/operations/${lookup}`);
                    }}
                >
                    <label className="grow min-w-0 text-sm">
                        Operation ID
                        <input
                            aria-label="gRPC operation ID"
                            required
                            pattern={grpcIDPattern}
                            className="input input-sm w-full"
                            value={lookup}
                            onChange={(event) => setLookup(event.target.value)}
                        />
                    </label>
                    <button className="btn btn-sm" type="submit">
                        Open operation
                    </button>
                </form>
            </section>
            {operation.isLoading && <p role="status">Loading operation…</p>}
            <GRPCOperationCard
                operation={operation.data}
                error={operation.error}
                fetching={operation.isFetching}
                refresh={operation.refetch}
            />
        </div>
    );
}
export default function GRPCPage() {
    const { pathname } = useLocation();
    const traffic = !/^\/grpc\/(?:campaigns|findings)(?:\/|$)/.test(pathname);
    return (
        <div className="min-w-0 w-full space-y-4">
            {traffic && (
                <nav aria-label="gRPC traffic tools" className="ff-local-nav">
                    {[
                        { to: "/grpc/recordings", label: "Recordings" },
                        { to: "/grpc/schemas", label: "Schemas & reflection" },
                        { to: "/grpc/replay", label: "Replay setup" },
                        { to: "/grpc/operations", label: "Operation status" },
                    ].map((item) => (
                        <NavLink
                            key={item.to}
                            to={item.to}
                            className={({ isActive }) => `ff-local-link${isActive ? " is-active" : ""}`}
                        >
                            {item.label}
                        </NavLink>
                    ))}
                </nav>
            )}
            <Routes>
                <Route index element={<Navigate to="recordings" replace />} />
                <Route path="recordings" element={<GRPCHistoryPage key="recording" kind="recording" />} />
                <Route path="recordings/:id" element={<GRPCObjectPage kind="recording" />} />
                <Route path="campaigns" element={<GRPCHistoryPage key="campaign" kind="campaign" />} />
                <Route path="campaigns/new" element={<RequestPage campaign />} />
                <Route path="campaigns/:id" element={<GRPCObjectPage kind="campaign" />} />
                <Route path="findings" element={<GRPCHistoryPage key="finding" kind="finding" />} />
                <Route path="findings/:id" element={<GRPCObjectPage kind="finding" />} />
                <Route path="schemas" element={<GRPCSchemasPage />} />
                <Route path="schemas/:id" element={<GRPCSchemasPage />} />
                <Route path="replay" element={<RequestPage />} />
                <Route path="operations" element={<OperationPage />} />
                <Route path="operations/:id" element={<OperationPage />} />
                <Route
                    path="*"
                    element={
                        <p>
                            gRPC page not found.{" "}
                            <Link className="link" to="/grpc">
                                Open gRPC history
                            </Link>
                        </p>
                    }
                />
            </Routes>
        </div>
    );
}
