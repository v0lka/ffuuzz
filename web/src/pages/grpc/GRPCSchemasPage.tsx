import { useEffect, useRef, useState } from "react";
import { Link, useNavigate, useParams } from "react-router-dom";
import { useQueryClient } from "@tanstack/react-query";
import { importGRPCProto } from "@/api/grpc";
import { useGRPCAction, useGRPCSchema } from "@/hooks/grpc";
import { ActionError } from "@/components/ActionError";
import { emptyGRPCConnection, GRPCConnectionFields } from "@/components/grpc/GRPCConnectionFields";
import { GRPCActionFeedback } from "@/components/grpc/GRPCShared";
import {
    grpcBytes,
    grpcIDPattern,
    grpcMetadata,
    grpcShape,
    validateGRPCID,
    validateGRPCTarget,
    validateGRPCTLS,
} from "@/utils/grpc";

// Explicit virtual filenames preserve imports without exposing server filesystem paths.
function ProtoUpload() {
    const [files, setFiles] = useState<{ name: string; content: string }[]>([]);
    const [pending, setPending] = useState(false),
        [reading, setReading] = useState(false);
    const [error, setError] = useState<Error | null>(null),
        [schemaID, setSchemaID] = useState("");
    const flight = useRef(false);
    const qc = useQueryClient();
    const choose = async (input: HTMLInputElement) => {
        const selected = Array.from(input.files ?? []);
        if (!selected.length) return;
        setError(null);
        setReading(true);
        try {
            if (files.length + selected.length > 32) throw new Error("Supply at most 32 proto files.");
            if (selected.some((file) => file.size > 131072))
                throw new Error("Each proto file must fit within 128 KiB.");
            if (
                selected.reduce((sum, file) => sum + file.size, 0) +
                    files.reduce((sum, file) => sum + grpcBytes(file.content), 0) >
                524288
            )
                throw new Error("Combined proto sources must fit within 512 KiB.");
            const added = await Promise.all(
                selected.map(async (file) => ({ name: file.name, content: await file.text() })),
            );
            setFiles((previous) => [...previous, ...added]);
        } catch (cause) {
            setError(cause as Error);
        } finally {
            setReading(false);
            input.value = "";
        }
    };
    const upload = async (event: React.FormEvent) => {
        event.preventDefault();
        if (flight.current || reading) return;
        setError(null);
        try {
            if (!files.length || files.length > 32) throw new Error("Supply 1–32 proto files.");
            const names = new Set<string>();
            for (const file of files) {
                if (
                    !/^[A-Za-z0-9_.\/-]+\.proto$/.test(file.name) ||
                    file.name.startsWith("/") ||
                    file.name.split("/").some((value) => !value || value === "." || value === "..") ||
                    file.name.startsWith("google/protobuf/") ||
                    names.has(file.name)
                )
                    throw new Error(
                        "Virtual paths must be distinct relative .proto paths without traversal or reserved google/protobuf files.",
                    );
                names.add(file.name);
                if (!file.content || grpcBytes(file.content) > 131072)
                    throw new Error("Proto files must be nonempty and at most 128 KiB each.");
            }
            if (
                files.reduce((sum, file) => sum + grpcBytes(file.content), 0) > 524288 ||
                grpcBytes(JSON.stringify({ files })) > 4194304
            )
                throw new Error("Proto bundle exceeds the source or JSON limit.");
            flight.current = true;
            setPending(true);
            const result = await importGRPCProto(files);
            setSchemaID(result.schema.id);
            setFiles([]);
            void qc.invalidateQueries({ queryKey: ["grpc", "schema", result.schema.id] });
        } catch (cause) {
            setError(cause instanceof Error ? cause : new Error("Could not import proto files."));
        } finally {
            flight.current = false;
            setPending(false);
        }
    };
    return (
        <section aria-label="Proto import" className="border border-base-300 rounded-box p-4 space-y-3 min-w-0">
            <div>
                <p className="ff-page-eyebrow">LOCAL FILES</p>
                <h2 className="font-semibold text-lg">Upload .proto bundle</h2>
            </div>
            <p className="text-sm opacity-70">
                Include service definitions and their imported dependencies. Well-known google/protobuf types are
                provided by the server. Maximum: 32 files, 128 KiB per file, 512 KiB of source, 4 MiB of JSON. No code
                generation or target traffic.
            </p>
            <form
                className="space-y-3"
                onSubmit={(event) => {
                    void upload(event);
                }}
            >
                <fieldset disabled={pending || reading} className="space-y-3 min-w-0">
                    <label className="block text-sm">
                        Proto files
                        <input
                            aria-label="Proto files"
                            type="file"
                            accept=".proto"
                            multiple
                            className="file-input w-full"
                            onChange={(event) => {
                                void choose(event.currentTarget);
                            }}
                        />
                    </label>
                    {files.map((file, index) => (
                        <div key={index} className="flex gap-2 items-end flex-wrap">
                            <label className="grow text-sm min-w-0">
                                Virtual import path
                                <input
                                    aria-label={`Proto virtual path ${index + 1}`}
                                    className="input input-sm w-full font-mono text-xs"
                                    required
                                    maxLength={256}
                                    value={file.name}
                                    onChange={(event) =>
                                        setFiles((previous) =>
                                            previous.map((value, i) =>
                                                i === index ? { ...value, name: event.target.value } : value,
                                            ),
                                        )
                                    }
                                />
                            </label>
                            <span className="text-xs">{grpcBytes(file.content)} bytes</span>
                            <button
                                type="button"
                                className="btn btn-sm"
                                onClick={() => setFiles((previous) => previous.filter((_, i) => i !== index))}
                            >
                                Remove file {index + 1}
                            </button>
                        </div>
                    ))}
                    <button
                        type="submit"
                        className="btn btn-primary btn-sm"
                        disabled={pending || reading || !files.length}
                    >
                        {pending ? "Importing…" : reading ? "Reading files…" : "Import proto schema"}
                    </button>
                </fieldset>
            </form>
            <ActionError error={error} action="Proto import failed" />
            {schemaID && (
                <p role="status" className="text-sm">
                    Schema imported.{" "}
                    <Link className="link link-primary" to={`/grpc/schemas/${schemaID}`}>
                        Open schema methods
                    </Link>
                </p>
            )}
        </section>
    );
}

// Reflection shares the connection limits and returns a durable discovery receipt.
function ReflectionForm() {
    const action = useGRPCAction();
    const [connection, setConnection] = useState(emptyGRPCConnection);
    const [error, setError] = useState<Error | null>(null);
    return (
        <section aria-label="gRPC reflection" className="border border-base-300 rounded-box p-4 space-y-4 min-w-0">
            <div>
                <p className="ff-page-eyebrow">TARGET DISCOVERY</p>
                <h2 className="font-semibold text-lg">Discover through reflection</h2>
            </div>
            <p className="text-sm opacity-70">
                Contact an explicit target that supports server reflection. Discovery is bounded and may fail when
                reflection is unavailable, authentication is required or TLS trust is missing.
            </p>
            <form
                autoComplete="off"
                onInvalidCapture={(event) => (event.target as Element).closest("details")?.setAttribute("open", "")}
                onSubmit={(event) => {
                    event.preventDefault();
                    void (async () => {
                        if (action.locked) return;
                        setError(null);
                        try {
                            validateGRPCTarget(connection.target);
                            validateGRPCTLS(connection.tls, connection.target);
                            const request = {
                                target_url: connection.target,
                                timeout_ms: connection.timeout,
                                metadata: grpcMetadata(connection.metadata),
                                tls: connection.tls,
                            };
                            if (await action.run("/grpc/discover", { request }))
                                setConnection((previous) => ({ ...previous, metadata: "{}", tls: {} }));
                        } catch (cause) {
                            setError(cause as Error);
                        }
                    })();
                }}
                className="space-y-4"
            >
                <fieldset disabled={action.locked} className="space-y-3 min-w-0">
                    <GRPCConnectionFields value={connection} onChange={setConnection} />
                    <button type="submit" className="btn btn-primary btn-sm" disabled={action.locked}>
                        {action.pending ? "Submitting…" : "Discover gRPC schema"}
                    </button>
                </fieldset>
            </form>
            <ActionError error={error} action="Check reflection settings" />
            <GRPCActionFeedback action={action} />
        </section>
    );
}
export function GRPCSchemasPage() {
    const { id = "" } = useParams();
    const navigate = useNavigate();
    const [lookup, setLookup] = useState(id);
    const [error, setError] = useState<Error | null>(null);
    const schema = useGRPCSchema(id);
    const data = schema.data?.pages[0];
    useEffect(() => {
        setLookup(id);
    }, [id]);
    return (
        <div className="space-y-6 min-w-0">
            <header className="ff-page-header">
                <div className="min-w-0">
                    <p className="ff-page-eyebrow">01 / INPUT · GRPC</p>
                    <h1 className="text-2xl font-bold">gRPC schemas</h1>
                    <p className="ff-page-intro">
                        Open a known schema, import .proto files or discover methods from an explicit target.
                    </p>
                </div>
                <Link className="btn btn-sm" to="/grpc/replay">
                    Prepare replay
                </Link>
            </header>
            <section aria-label="Open saved gRPC schema" className="ff-lookup-panel">
                <form
                    className="flex gap-2 items-end flex-wrap w-full"
                    onSubmit={(event) => {
                        event.preventDefault();
                        try {
                            validateGRPCID(lookup, "Schema ID");
                            setError(null);
                            navigate(`/grpc/schemas/${lookup}`);
                        } catch (cause) {
                            setError(cause as Error);
                        }
                    }}
                >
                    <label className="grow text-sm min-w-0">
                        Open schema ID
                        <input
                            aria-label="Open gRPC schema ID"
                            required
                            pattern={grpcIDPattern}
                            className="input input-sm w-full"
                            value={lookup}
                            onChange={(event) => setLookup(event.target.value)}
                        />
                    </label>
                    <button type="submit" className="btn btn-sm">
                        Open schema
                    </button>
                </form>
                <ActionError error={error} action="Check schema ID" />
            </section>
            {id && (
                <section aria-label="gRPC schema" className="border border-base-300 rounded-box p-4 space-y-3 min-w-0">
                    <h2 className="font-semibold text-lg">Schema methods</h2>
                    <p className="font-mono text-xs break-all">{id}</p>
                    {schema.isLoading && <p role="status">Loading schema…</p>}
                    <ActionError error={schema.error} action="Could not load schema" />
                    <button
                        type="button"
                        className="btn btn-sm"
                        disabled={schema.isFetching}
                        onClick={() => {
                            void schema.refetch();
                        }}
                    >
                        Refresh schema
                    </button>
                    {data && (
                        <>
                            <p className="text-sm">
                                {data.file_count} files · {data.method_count} methods
                            </p>
                            <p className="text-xs break-all">Digest: {data.digest}</p>
                            <ul className="space-y-3">
                                {schema.data?.pages
                                    .flatMap((page) => page.methods)
                                    .map((method) => (
                                        <li
                                            key={method.path}
                                            className="border border-base-300 rounded p-3 text-sm min-w-0"
                                        >
                                            <p className="font-mono break-all">{method.path}</p>
                                            <p>{grpcShape(method)}</p>
                                            <p className="text-xs break-all">
                                                {method.input_type} → {method.output_type}
                                            </p>
                                            <Link
                                                className="link link-primary"
                                                to={`/grpc/replay?schema_id=${id}&method=${encodeURIComponent(method.path)}`}
                                            >
                                                Prepare replay
                                            </Link>
                                        </li>
                                    ))}
                            </ul>
                            {schema.hasNextPage && (
                                <button
                                    type="button"
                                    className="btn btn-sm"
                                    disabled={schema.isFetchingNextPage}
                                    onClick={() => {
                                        void schema.fetchNextPage();
                                    }}
                                >
                                    Load more methods
                                </button>
                            )}
                        </>
                    )}
                </section>
            )}
            <div className="grid xl:grid-cols-2 gap-5 items-start min-w-0">
                <ProtoUpload />
                <ReflectionForm />
            </div>
        </div>
    );
}
