import { useId, useState } from "react";

export interface MetricPoint {
    at: string;
    value: number | null;
}
const number = (value: number) => new Intl.NumberFormat(undefined, { maximumFractionDigits: 2 }).format(value);
const time = (value: string) => new Date(value).toLocaleTimeString();

// Only persisted samples are plotted; null observations break the line.
export function RateChart({ title, points, unit = "/sec" }: { title: string; points: MetricPoint[]; unit?: string }) {
    const id = useId();
    const [focused, setFocused] = useState<number>();
    const measured = points.filter(
        (point) => point.value !== null && Number.isFinite(point.value) && Number.isFinite(Date.parse(point.at)),
    );
    const times = points.map((point) => Date.parse(point.at)).filter(Number.isFinite);
    const first = Math.min(...times),
        last = Math.max(...times);
    const max = Math.max(1, ...measured.map((point) => point.value!));
    const x = (at: string) => 52 + ((Date.parse(at) - first) / (last - first || 1)) * 520;
    const y = (value: number) => 160 - (value / max) * 125;
    let path = "",
        gap = true;
    points.forEach((point) => {
        if (point.value === null || !Number.isFinite(point.value) || !Number.isFinite(Date.parse(point.at))) {
            gap = true;
            return;
        }
        path += `${gap ? "M" : "L"}${x(point.at)},${y(point.value)} `;
        gap = false;
    });
    const selected = focused === undefined ? measured[measured.length - 1] : points[focused];
    return (
        <figure aria-label={title} className="rounded-box border border-base-300 p-4 min-w-0">
            <figcaption id={id} className="font-semibold text-sm">
                {title}
            </figcaption>
            {!measured.length ? (
                <p className="text-sm opacity-70 py-8">No measured samples available.</p>
            ) : (
                <>
                    <p className="text-sm my-2" aria-live="polite">
                        {selected && selected.value !== null
                            ? `${time(selected.at)} · ${number(selected.value)}${unit}`
                            : "Unavailable sample"}
                    </p>
                    <svg viewBox="0 0 610 205" className="w-full text-primary" role="img" aria-labelledby={id}>
                        <line x1="52" x2="572" y1="160" y2="160" stroke="currentColor" opacity=".3" />
                        <line x1="52" x2="52" y1="35" y2="160" stroke="currentColor" opacity=".3" />
                        {[0, max / 2, max].map((value) => (
                            <g key={value}>
                                <line x1="52" x2="572" y1={y(value)} y2={y(value)} stroke="currentColor" opacity=".1" />
                                <text x="46" y={y(value) + 4} textAnchor="end" fill="currentColor" fontSize="11">
                                    {number(value)}
                                </text>
                            </g>
                        ))}
                        <path d={path} fill="none" stroke="currentColor" strokeWidth="2" />
                        {points.map((point, index) =>
                            point.value === null ||
                            !Number.isFinite(point.value) ||
                            !Number.isFinite(Date.parse(point.at)) ? null : (
                                <circle
                                    key={`${point.at}:${index}`}
                                    cx={x(point.at)}
                                    cy={y(point.value)}
                                    r={focused === index ? 5 : 3}
                                    fill="currentColor"
                                    tabIndex={0}
                                    onFocus={() => setFocused(index)}
                                    onBlur={() => setFocused(undefined)}
                                    onMouseEnter={() => setFocused(index)}
                                    onMouseLeave={() => setFocused(undefined)}
                                >
                                    <title>
                                        {time(point.at)}: {number(point.value)}
                                        {unit}
                                    </title>
                                </circle>
                            ),
                        )}
                        <text x="52" y="185" fontSize="11" fill="currentColor">
                            {time(new Date(first).toISOString())}
                        </text>
                        <text x="572" y="185" textAnchor="end" fontSize="11" fill="currentColor">
                            {time(new Date(last).toISOString())}
                        </text>
                    </svg>
                </>
            )}
            <details className="text-xs mt-2">
                <summary className="cursor-pointer">View {title.toLowerCase()} data</summary>
                <div className="max-h-48 overflow-auto">
                    <table className="table table-xs" aria-label={`${title} samples`}>
                        <thead>
                            <tr>
                                <th>Time</th>
                                <th>Rate {unit}</th>
                            </tr>
                        </thead>
                        <tbody>
                            {points.map((point, index) => (
                                <tr key={index}>
                                    <td>{point.at}</td>
                                    <td>{point.value === null ? "Unavailable" : number(point.value)}</td>
                                </tr>
                            ))}
                        </tbody>
                    </table>
                </div>
            </details>
        </figure>
    );
}

export function HistogramChart({ title, bins }: { title: string; bins: { label: string; count: number }[] }) {
    const max = Math.max(1, ...bins.map((bin) => bin.count));
    return (
        <figure aria-label={title} className="rounded-box border border-base-300 p-4 min-w-0">
            <figcaption className="font-semibold text-sm mb-3">{title}</figcaption>
            {!bins.some((bin) => bin.count > 0) && (
                <p className="text-sm opacity-70 mb-2">No observations in this histogram.</p>
            )}
            <table className="w-full text-xs" aria-label={`${title} histogram`}>
                <thead>
                    <tr>
                        <th className="text-left">Bucket</th>
                        <th className="text-left">Distribution</th>
                        <th className="text-right">Requests</th>
                    </tr>
                </thead>
                <tbody>
                    {bins.map((bin) => (
                        <tr key={bin.label}>
                            <th scope="row" className="text-left font-normal py-1 pr-2">
                                {bin.label}
                            </th>
                            <td className="w-1/2">
                                <div className="bg-base-200 rounded h-4 overflow-hidden">
                                    <div
                                        className="h-full bg-primary"
                                        style={{ width: `${(bin.count / max) * 100}%` }}
                                    />
                                </div>
                            </td>
                            <td className="text-right pl-2 tabular-nums">{number(bin.count)}</td>
                        </tr>
                    ))}
                </tbody>
            </table>
        </figure>
    );
}
