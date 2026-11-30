export interface DiffLine {
    text: string;
    number: number;
}
export interface DiffRow {
    original?: DiffLine;
    candidate?: DiffLine;
    changed: boolean;
}
export const DIFF_MAX_CHARACTERS = 32768;
export const DIFF_MAX_LINES = 240;

// Compare literal captured text. Syntax coloring never parses or rewrites values.
export function prepareDiffText(text: string, truncated = false) {
    let end = Math.min(text.length, DIFF_MAX_CHARACTERS);
    // A bounded prefix must not manufacture a replacement character by splitting a pair.
    if (end < text.length && /[\ud800-\udbff]/.test(text[end - 1] ?? "") && /[\udc00-\udfff]/.test(text[end] ?? ""))
        end--;
    const display = text.slice(0, end);
    let limited = text.length > display.length;
    const json = !truncated && !limited && /^[\s]*[\[{]/.test(display);
    const all = display.split("\n");
    limited ||= all.length > DIFF_MAX_LINES;
    return { lines: all.slice(0, DIFF_MAX_LINES), json, limited };
}

// A bounded LCS aligns insertions without shifting every subsequent line.
export function alignDiffLines(original: string[], candidate: string[]): DiffRow[] {
    const a = original.slice(0, DIFF_MAX_LINES),
        b = candidate.slice(0, DIFF_MAX_LINES);
    const width = b.length + 1;
    const scores = new Uint16Array((a.length + 1) * width);
    for (let i = a.length - 1; i >= 0; i--)
        for (let j = b.length - 1; j >= 0; j--) {
            scores[i * width + j] =
                a[i] === b[j]
                    ? 1 + scores[(i + 1) * width + j + 1]!
                    : Math.max(scores[(i + 1) * width + j]!, scores[i * width + j + 1]!);
        }
    const rows: DiffRow[] = [];
    let i = 0,
        j = 0;
    while (i < a.length || j < b.length) {
        if (i < a.length && j < b.length && a[i] === b[j]) {
            rows.push({
                original: { text: a[i]!, number: i + 1 },
                candidate: { text: b[j]!, number: j + 1 },
                changed: false,
            });
            i++;
            j++;
        } else if (i < a.length && (j === b.length || scores[(i + 1) * width + j]! >= scores[i * width + j + 1]!)) {
            rows.push({ original: { text: a[i]!, number: i + 1 }, changed: true });
            i++;
        } else {
            rows.push({ candidate: { text: b[j]!, number: j + 1 }, changed: true });
            j++;
        }
    }
    return rows;
}
