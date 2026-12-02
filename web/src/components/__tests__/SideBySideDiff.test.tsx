import { describe, it, expect } from "vitest";
import { render, screen } from "@testing-library/react";
import { SideBySideDiff } from "@/components/SideBySideDiff";
import { alignDiffLines, prepareDiffText, DIFF_MAX_LINES, DIFF_MAX_CHARACTERS } from "@/utils/textDiff";

describe("Side-by-side HTTP content comparison", () => {
    it("aligns an insertion while preserving the subsequent matching line and original numbers", () => {
        const rows = alignDiffLines(["start", "end"], ["start", "inserted", "end"]);
        expect(rows[1]).toEqual({ candidate: { text: "inserted", number: 2 }, changed: true });
        expect(rows[2]).toEqual({ original: { text: "end", number: 2 }, candidate: { text: "end", number: 3 }, changed: false });
    });
    it("colors literal JSON without executing HTML", () => {
        const { container } = render(<SideBySideDiff title="Request body" original={{ state: "available", text: '{"a":1}' }} candidate={{ state: "available", text: '{"a":2,"html":"<img src=x onerror=alert(1)>"}' }} />);
        expect(container.querySelector('[data-json-token="key"]')).toHaveTextContent('"a":');
        expect(container.querySelector('[data-change="removed"]')).toHaveTextContent("1");
        expect(container.querySelector('[data-change="added"]')).toHaveTextContent("2");
        expect(container.querySelector("img")).toBeNull();
        expect(screen.getByText(/<img src=x/)).toBeInTheDocument();
    });
    it("keeps truncated JSON literal and explicitly reports partial comparison", () => {
        expect(prepareDiffText('{"a":1}', true)).toMatchObject({ lines: ['{"a":1}'], json: false });
        render(<SideBySideDiff title="Response body" original={{ state: "available", text: "{}" }} candidate={{ state: "truncated", text: '{"a":', truncated: true }} />);
        expect(screen.getByText(/Truncated preview/)).toBeInTheDocument();
        expect(screen.getByText(/Comparison is incomplete/)).toBeInTheDocument();
    });
    it("does not infer added content when the original is unavailable", () => {
        const { container } = render(<SideBySideDiff title="Response body" candidate={{ state: "available", text: "candidate", source: "artifact.session.entries[12].response" }} />);
        expect(screen.getByText(/Unavailable —/)).toBeInTheDocument();
        expect(screen.getByText("artifact.session.entries[12].response")).toBeInTheDocument();
        expect(container.querySelector('[data-change="added"]')).toBeNull();
    });
    it("distinguishes a captured empty body from an unavailable body", () => {
        render(<SideBySideDiff title="Body" original={{ state: "empty", text: "" }} candidate={{ state: "binary" }} />);
        expect(screen.getByText("Empty captured content.")).toBeInTheDocument();
        expect(screen.getByText("State: binary")).toBeInTheDocument();
    });
    it("bounds literal text and line alignment", () => {
        const prepared = prepareDiffText(Array.from({ length: 1000 }, (_, i) => `{"item":${i}}`).join("\n"));
        expect(prepared.lines).toHaveLength(DIFF_MAX_LINES); expect(prepared.limited).toBe(true);
        const long = prepareDiffText("x".repeat(DIFF_MAX_CHARACTERS + 1));
        expect(long.limited).toBe(true); expect(long.lines[0]).toHaveLength(DIFF_MAX_CHARACTERS);
        const split = prepareDiffText("x".repeat(DIFF_MAX_CHARACTERS - 1) + "🌍");
        expect(split.lines[0]).toBe("x".repeat(DIFF_MAX_CHARACTERS - 1)); expect(split.limited).toBe(true);
    });
    it.each([
        ['{"n":9007199254740992}', '{"n":9007199254740993}'],
        ['{"a":1,"a":2}', '{"a":2}'], ['{"n":-0}', '{"n":0}'],
        ['{"n":1.00}', '{"n":1}'], ['{"n":1e3}', '{"n":1000}'],
        ['{"a":"\\u0061"}', '{"a":"a"}'], ['{"a":1}', '{ "a":1 }'],
    ])("never hides a literal HTTP difference (%#)", (a, b) => {
        const left = prepareDiffText(a), right = prepareDiffText(b);
        expect(left.lines.join("\n")).toBe(a); expect(right.lines.join("\n")).toBe(b);
        const { container } = render(<SideBySideDiff title="Literal body" original={{ state: "available", text: a }} candidate={{ state: "available", text: b }} />);
        expect(container.querySelector('[data-change="removed"] code')?.textContent).toBe(a);
        expect(container.querySelector('[data-change="added"] code')?.textContent).toBe(b);
        expect(screen.queryByText("No differences in the available content.")).not.toBeInTheDocument();
    });
});
