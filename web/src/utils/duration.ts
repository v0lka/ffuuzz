const LIMIT = 1n << 63n;
const units: Record<string, bigint> = {
    ns: 1n,
    us: 1000n,
    µs: 1000n,
    μs: 1000n,
    ms: 1000000n,
    s: 1000000000n,
    m: 60000000000n,
    h: 3600000000000n,
};

// Match Go time.ParseDuration, including its float64 fractional rounding and int64 bounds.
export function parseGoDuration(input: string): bigint | undefined {
    const negative = input.startsWith("-");
    const text = /^[+-]/.test(input) ? input.slice(1) : input;
    if (text === "0") return 0n;
    if (!text) return undefined;
    const token = /(\d*)(?:\.(\d*))?(ns|us|µs|μs|ms|s|m|h)/y;
    let position = 0,
        total = 0n;
    while (position < text.length) {
        token.lastIndex = position;
        const match = token.exec(text);
        if (!match || !(match[1] || match[2])) return undefined;
        const whole = (match[1] || "0").replace(/^0+(?=\d)/, "");
        if (whole.length > 19) return undefined;
        const integer = BigInt(whole),
            unit = units[match[3]!]!;
        if (integer > LIMIT / unit) return undefined;
        let fraction = 0n,
            scale = 1;
        for (const digit of match[2] ?? "") {
            if (fraction > (LIMIT - 1n) / 10n) break;
            const next = fraction * 10n + BigInt(digit);
            if (next > LIMIT) break;
            fraction = next;
            scale *= 10;
        }
        total += integer * unit + BigInt(Math.floor(Number(fraction) * (Number(unit) / scale)));
        if (total > LIMIT) return undefined;
        position = token.lastIndex;
    }
    if (!negative && total === LIMIT) return undefined;
    return negative ? -total : total;
}

// Validate the exact string sent to the server; optional nested empties reset defaults.
export function durationError(value: string, field: string): string | undefined {
    if (value === "" && (field === "tls.handshake_timeout" || field === "llm.timeout")) return undefined;
    const duration = parseGoDuration(value);
    if (duration === undefined)
        return "Use a valid Go duration (e.g. 1m30s, .5s or 500ms), without surrounding whitespace.";
    if (duration <= 0n) return "Must be a positive duration.";
    if (field === "llm.timeout" && (duration < 1000000n || duration > 600000000000n))
        return "Must be between 1ms and 10m.";
    return undefined;
}
