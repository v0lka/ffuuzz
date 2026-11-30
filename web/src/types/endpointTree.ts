export interface EndpointFilter {
    scheme: string;
    host: string;
    port: number;
    pathPrefix: string;
}

export interface ContextMenuState {
    x: number;
    y: number;
    scheme: string;
    host: string;
    port: number;
    pathPrefix: string;
    label: string;
}
