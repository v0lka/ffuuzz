import { describe, expect, it } from "vitest";
import { durationError, parseGoDuration } from "../duration";

// Golden cases follow Go's time.ParseDuration grammar, rounding and signed int64 range.
describe("Go duration compatibility", () => {
    it.each([
        ["1m30s", 90000000000n], [".5s", 500000000n], ["1.s", 1000000000n], ["+1s", 1000000000n],
        ["1ns", 1n], ["1us", 1000n], ["1µs", 1000n], ["1μs", 1000n], ["1ms", 1000000n],
        ["1h2m3.004005006s", 3723004005006n], ["1s1s", 2000000000n], ["0.1ns", 0n], ["0", 0n], ["-0", 0n],
        ["9223372036854775807ns", 9223372036854775807n], ["-9223372036854775808ns", -9223372036854775808n],
        ["2562047h47m16.854775807s", 9223372036854775807n], [".999999999999999999999999999s", 1000000000n],
    ] as const)("parses %s without losing nanoseconds", (value, expected) => { expect(parseGoDuration(value)).toBe(expected); });
    it.each(["", " 1s", "1s ", "1 s", "1S", "1d", "1e3s", ".s", "--1s", "1s+2s", "1", "9223372036854775808ns", "-9223372036854775809ns", "2562047h47m16.854775808s", "9223372036854775807ns1ns"])("rejects invalid or overflowing %j", value => {
        expect(parseGoDuration(value)).toBeUndefined();
    });
    it.each(["0", "0s", "-1s", ".1ns"])("requires positive settings: %s", value => { expect(durationError(value, "req_timeout")).toContain("positive"); });
    it.each(["1ms", ".001s", "1000μs", "1m30s", "10m", "600000ms"])("accepts an LLM timeout within bounds: %s", value => { expect(durationError(value, "llm.timeout")).toBeUndefined(); });
    it.each(["999us", ".999ms", "10m1ns", "601s"])("rejects an LLM timeout outside bounds: %s", value => { expect(durationError(value, "llm.timeout")).toContain("1ms and 10m"); });
    it("retains independent optional empty resets without trimming input", () => {
        expect(durationError("", "llm.timeout")).toBeUndefined(); expect(durationError("", "tls.handshake_timeout")).toBeUndefined();
        expect(durationError("", "req_timeout")).toBeTruthy(); expect(durationError(" .5s ", "req_timeout")).toBeTruthy();
    });
});
