export function decodeBase64Bytes(encoded: string) {
    return Uint8Array.from(atob(encoded), (character) => character.charCodeAt(0));
}

type DecodedBody = { state: "text"; text: string } | { state: "binary" | "invalid_encoding" };

// Never replace invalid bytes or strip a BOM: either preserve text or report encoding loss.
export function decodeBodyBytes(bytes: Uint8Array): DecodedBody {
    try {
        const text = new TextDecoder("utf-8", { fatal: true, ignoreBOM: true }).decode(bytes);
        if (/[\u0000-\u0008\u000b\u000c\u000e-\u001f]/.test(text)) return { state: "binary" };
        return { state: "text", text };
    } catch {
        return { state: "invalid_encoding" };
    }
}

// Invalid base64 follows the same explicit failure path as malformed UTF-8.
export function decodeBodyText(encoded: string): DecodedBody {
    try {
        return decodeBodyBytes(decodeBase64Bytes(encoded));
    } catch {
        return { state: "invalid_encoding" };
    }
}
