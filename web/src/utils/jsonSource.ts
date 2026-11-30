// Retain one top-level value's source bytes; callers validate the complete JSON separately.
export function topLevelJSONValue(source: string, name: string): string | undefined {
    const whitespace = (start: number) => {
        while (/[ \t\r\n]/.test(source[start] ?? "")) start++;
        return start;
    };
    const stringEnd = (start: number) => {
        for (let index = start + 1; index < source.length; index++) {
            if (source[index] === "\\") index++;
            else if (source[index] === '"') return index + 1;
        }
        throw new SyntaxError("Unterminated JSON string.");
    };
    const valueEnd = (start: number) => {
        if (source[start] === '"') return stringEnd(start);
        if (source[start] === "{" || source[start] === "[") {
            let depth = 0;
            for (let index = start; index < source.length; index++) {
                const character = source[index];
                if (character === '"') index = stringEnd(index) - 1;
                else if (character === "{" || character === "[") depth++;
                else if ((character === "}" || character === "]") && --depth === 0) return index + 1;
            }
            throw new SyntaxError("Unterminated JSON value.");
        }
        let end = start;
        while (end < source.length && !/[ \t\r\n,}\]]/.test(source[end]!)) end++;
        return end;
    };

    // Walking object members skips nested keys and quoted HTTP bodies entirely.
    let index = whitespace(0),
        result: string | undefined;
    if (source[index++] !== "{") return undefined;
    while (index < source.length) {
        index = whitespace(index);
        if (source[index] === "}") return result;
        if (source[index] !== '"') return undefined;
        const end = stringEnd(index),
            key: unknown = JSON.parse(source.slice(index, end));
        index = whitespace(end);
        if (source[index++] !== ":") return undefined;
        const start = whitespace(index);
        index = valueEnd(start);
        if (index === start) return undefined;
        if (key === name) result = source.slice(start, index);
        index = whitespace(index);
        if (source[index] === "}") return result;
        if (source[index++] !== ",") return undefined;
    }
    return undefined;
}
