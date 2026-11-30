import { describe, expect, it } from "vitest";
import { findingWorkspace } from "../findingWorkspace";

describe("finding workspace URLs", () => {
    it.each([
        ["", "", "evidence"], ["", "#artifact", "evidence"], ["", "#review", "assessment"],
        ["?analysis_id=attempt-1", "", "assessment"],
        ["?analysis_id=attempt-1", "#artifact", "evidence"],
        ["?analysis_id=attempt-1", "#review", "assessment"],
        ["?tab=reproduction", "#review", "reproduction"],
        ["?tab=history&analysis_id=attempt-1", "#artifact", "history"],
        ["?tab=evidence&analysis_id=attempt-1", "#review", "evidence"],
        ["?tab=assessment", "#artifact", "assessment"],
        ["?tab=invalid&analysis_id=attempt-1", "", "assessment"],
        ["?tab=invalid", "#artifact", "evidence"],
    ])("opens %s %s in the correct panel", (search, hash, expected) => {
        expect(findingWorkspace(search, hash)).toBe(expected);
    });
});
