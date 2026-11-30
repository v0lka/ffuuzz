import { decodeBase64Bytes } from "@/utils/body";

// A download never injects report HTML or executes exported shell commands.
export function downloadBlob(blob: Blob, filename: string) {
    const url = URL.createObjectURL(blob);
    const anchor = document.createElement("a");
    anchor.href = url;
    anchor.download = filename.replace(/[^a-zA-Z0-9._-]/g, "_");
    document.body.appendChild(anchor);
    try {
        anchor.click();
    } finally {
        anchor.remove();
        setTimeout(() => URL.revokeObjectURL(url), 1_000);
    }
}

export function decodeBodyFile(content: string): Blob {
    const bytes = decodeBase64Bytes(content);
    return new Blob([bytes], { type: "application/octet-stream" });
}
