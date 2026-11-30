import type { TargetInfo } from "@/types/api";

export function targetAuthority({ host, port }: Pick<TargetInfo, "host" | "port">): string {
    return `${host.includes(":") && !host.startsWith("[") ? `[${host}]` : host}:${port}`;
}

export function targetOrigin(target: Pick<TargetInfo, "scheme" | "host" | "port">): string {
    return `${target.scheme}://${targetAuthority(target)}`;
}
