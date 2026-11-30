import { defineConfig, type ProxyOptions } from "vite";
import react from "@vitejs/plugin-react";
import tailwindcss from "@tailwindcss/vite";
import path from "path";
import { devProxyHeaders } from "./src/utils/devProxy";

// Development alone translates known UI origins; backend Host/Origin checks stay intact.
const localProxy: ProxyOptions = {
    target: "http://localhost:8081", changeOrigin: true,
    configure(proxy) {
        proxy.on("proxyReq", (outgoing, request) => {
            for (const [name, value] of Object.entries(devProxyHeaders(request.headers))) outgoing.setHeader(name, value);
        });
    },
};

export default defineConfig({
    plugins: [react(), tailwindcss()],
    base: "/ui/",
    resolve: {
        alias: {
            "@": path.resolve(__dirname, "./src"),
        },
    },
    build: {
        outDir: "dist",
        emptyOutDir: true,
        // Shared runtimes stay cached while route-specific forms load on demand.
        rollupOptions: {
            output: {
                manualChunks(id) {
                    if (!id.includes("node_modules")) return;
                    if (/\/node_modules\/(react|react-dom|scheduler)\//.test(id)) return "react-runtime";
                    if (/\/node_modules\/(react-router|react-router-dom)\//.test(id)) return "router";
                    if (id.includes("/node_modules/@tanstack/")) return "query";
                },
            },
        },
    },
    server: {
        host: "127.0.0.1",
        port: 5173,
        strictPort: true,
        proxy: {
            "/api": localProxy,
            "/healthz": localProxy,
            "/metrics": localProxy,
        },
    },
});
