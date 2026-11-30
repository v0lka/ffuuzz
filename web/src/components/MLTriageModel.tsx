import type { MLClassificationMetrics, MLTriageModelRecord } from "@/types/mlTriage";
import { formatDateTime } from "./TimeAgo";
import { MLFeatureCoverage } from "./MLFeatureCoverage";

const value = (n?: number) =>
    n === undefined ? "Unavailable" : n.toLocaleString(undefined, { maximumSignificantDigits: 6 });
function Metrics({
    caption,
    headers,
    rows,
}: {
    caption: string;
    headers: string[];
    rows: { name: string; values: (number | undefined)[] }[];
}) {
    return (
        <div className="overflow-x-auto">
            <table className="table table-xs" aria-label={caption}>
                <caption className="text-left font-semibold mb-2">{caption}</caption>
                <thead>
                    <tr>
                        <th>Metric</th>
                        {headers.map((header, i) => (
                            <th key={i}>{header}</th>
                        ))}
                    </tr>
                </thead>
                <tbody>
                    {rows.map((row) => (
                        <tr key={row.name}>
                            <th scope="row">{row.name}</th>
                            {row.values.map((n, i) => (
                                <td key={i}>{value(n)}</td>
                            ))}
                        </tr>
                    ))}
                </tbody>
            </table>
        </div>
    );
}

// Held-out measurements describe this snapshot; they do not verify real-world quality.
export function MLTriageModelDetails({ model }: { model: MLTriageModelRecord }) {
    const s = model.summary,
        c = s.classifier,
        r = s.ranker;
    const metrics: { key: keyof MLClassificationMetrics; label: string }[] = [
        { key: "examples", label: "Examples" },
        { key: "groups", label: "Groups" },
        { key: "accuracy", label: "Accuracy" },
        { key: "balanced_accuracy", label: "Balanced accuracy" },
        { key: "precision", label: "Precision" },
        { key: "recall", label: "Recall" },
        { key: "f1", label: "F1" },
        { key: "auroc", label: "AUROC" },
        { key: "average_precision", label: "Average precision" },
        { key: "brier", label: "Brier score" },
        { key: "true_positive", label: "Classifier TP" },
        { key: "false_positive", label: "Classifier FP" },
        { key: "true_negative", label: "Classifier TN" },
        { key: "false_negative", label: "Classifier FN" },
    ];
    return (
        <section aria-label="Selected ML triage model" className="space-y-4 min-w-0">
            <p className="text-sm">
                Model state: <strong>{s.state}</strong> · saved {formatDateTime(model.created_at)}
            </p>
            <p className="text-sm">
                Feature schema:{" "}
                <strong>
                    v{s.feature_schema_version}
                    {s.feature_schema_version === 1 ? " (legacy)" : ""}
                </strong>
            </p>
            {s.state === "insufficient_data" && (
                <p role="status" className="text-warning text-sm">
                    Insufficient labeled data is a saved result. Add usable human labels or priorities across groups,
                    then explicitly train a new model.
                </p>
            )}
            <div className="grid sm:grid-cols-2 gap-3">
                {[
                    { name: "Classifier", part: c },
                    { name: "Ranker", part: r },
                ].map(({ name, part }) => (
                    <section
                        key={name}
                        aria-label={`ML triage ${name.toLowerCase()} state`}
                        className="border border-base-300 rounded-box p-3 text-sm space-y-1"
                    >
                        <h3 className="font-semibold">
                            {name}: {part.state}
                        </h3>
                        {part.reason_code && (
                            <p className="break-all">
                                Reason: <code>{part.reason_code}</code>
                            </p>
                        )}
                        <p>
                            Training samples: {part.train_samples}
                            {"train_pairs" in part ? ` · training pairs: ${part.train_pairs}` : ""}
                        </p>
                        <p className="text-xs break-all">Algorithm: {part.algorithm_version}</p>
                    </section>
                ))}
            </div>
            <MLFeatureCoverage coverage={s.feature_coverage} samples={s.samples} />
            <details className="border border-base-300 rounded-box p-3 space-y-3">
                <summary className="cursor-pointer font-semibold text-sm">
                    Training groups and validation/test metrics
                </summary>
                <p className="text-xs opacity-70 pt-3">
                    Classifier positive class is the human false_positive label. Matrix TP/FP counts are classifier
                    outcomes. Missing metrics are unavailable, not zero. Endpoint grouping does not guarantee
                    independent root causes.
                </p>
                <Metrics
                    caption="Classifier held-out metrics and baseline"
                    headers={["Validation", "Validation baseline", "Test", "Test baseline"]}
                    rows={metrics.map(({ key, label }) => ({
                        name: label,
                        values: [
                            c.validation?.[key],
                            c.validation_baseline?.[key],
                            c.test?.[key],
                            c.test_baseline?.[key],
                        ],
                    }))}
                />
                <Metrics
                    caption="Ranker held-out metrics and baseline"
                    headers={["Validation", "Test"]}
                    rows={(
                        [
                            ["examples", "Examples"],
                            ["groups", "Groups"],
                            ["comparable_pairs", "Comparable pairs"],
                            ["ndcg_at_10", "NDCG@10"],
                            ["baseline_ndcg_at_10", "Baseline NDCG@10"],
                            ["pairwise_accuracy", "Pairwise accuracy"],
                            ["baseline_pairwise_accuracy", "Baseline pairwise accuracy"],
                        ] as const
                    ).map(([key, label]) => ({ name: label, values: [r.validation?.[key], r.test?.[key]] }))}
                />
                <div className="overflow-x-auto">
                    <table className="table table-xs" aria-label="ML training split counts">
                        <thead>
                            <tr>
                                <th>Split</th>
                                <th>Examples / groups</th>
                                <th>Human TP / FP</th>
                                <th>TP groups / FP groups</th>
                                <th>Priority examples / groups / levels</th>
                            </tr>
                        </thead>
                        <tbody>
                            {(["train", "validation", "test"] as const).map((name) => {
                                const n = s.samples[name];
                                return (
                                    <tr key={name}>
                                        <th scope="row">{name}</th>
                                        <td>
                                            {n.examples} / {n.groups}
                                        </td>
                                        <td>
                                            {n.true_positive} / {n.false_positive}
                                        </td>
                                        <td>
                                            {n.true_positive_groups} / {n.false_positive_groups}
                                        </td>
                                        <td>
                                            {n.priority_examples} / {n.priority_groups} / {n.priority_levels}
                                        </td>
                                    </tr>
                                );
                            })}
                        </tbody>
                    </table>
                </div>
                <p className="text-xs opacity-70">
                    Input examples: {s.samples.input_examples} · duplicates removed: {s.samples.duplicates_removed}.
                    Snapshots are bounded to 1,000 examples, 128 encoded features, 4,096 ranking pairs and 2 MiB;
                    fitting is bounded to 30 seconds.
                </p>
            </details>
            <details className="border border-base-300 rounded-box p-3 min-w-0">
                <summary className="cursor-pointer text-sm font-semibold">Model provenance and limitations</summary>
                <dl className="text-xs space-y-2 pt-3 break-all">
                    <div>
                        <dt>Model ID</dt>
                        <dd className="font-mono">{model.model_id}</dd>
                    </div>
                    <div>
                        <dt>Model digest</dt>
                        <dd className="font-mono">{model.model_digest}</dd>
                    </div>
                    <div>
                        <dt>Dataset SHA-256</dt>
                        <dd className="font-mono">{s.dataset_sha256}</dd>
                    </div>
                    <div>
                        <dt>Training campaigns</dt>
                        <dd>{model.training_campaign_ids.join(", ")}</dd>
                    </div>
                    <div>
                        <dt>Label source</dt>
                        <dd>{s.label_source}</dd>
                    </div>
                    <div>
                        <dt>Algorithm / schema / feature schema</dt>
                        <dd>
                            {s.algorithm_version} / {s.schema_version} / {s.feature_schema_version}
                        </dd>
                    </div>
                    <div>
                        <dt>Seed / trees / depth / ranking iterations</dt>
                        <dd>
                            {s.config.seed} / {s.config.trees} / {s.config.max_depth} / {s.config.rank_iterations}
                        </dd>
                    </div>
                </dl>
                <ul className="list-disc pl-5 text-xs space-y-1 mt-3">
                    {s.limitations.map((code, index) => (
                        <li key={index} className="break-all">
                            {code}
                        </li>
                    ))}
                </ul>
            </details>
        </section>
    );
}
