import { expect, it } from "vitest";
import { readPollInterval } from "../polling";

it("backs off failed reads and restores the normal cadence after recovery", () => {
    expect(readPollInterval({ state: { status: "error" } }, 1000)).toBe(30000);
    expect(readPollInterval({ state: { status: "success" } }, 1000)).toBe(1000);
    expect(readPollInterval({ state: { status: "error" } }, false)).toBe(false);
    expect(readPollInterval({ state: { status: "error" } }, 60000)).toBe(60000);
});
