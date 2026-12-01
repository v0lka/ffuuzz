import "@testing-library/jest-dom/vitest";
import { cleanup, configure } from "@testing-library/react";
import { afterEach, beforeEach, vi } from "vitest";

// Real HTTP and lazy page imports can exceed the one-second default on CI.
configure({ asyncUtilTimeout: 3_000 });

afterEach(() => {
    cleanup();
});

// jsdom provides random bytes but omits the browser's cryptographic digest API.
if (!globalThis.crypto.subtle) {
    const { webcrypto } = await vi.importActual<{ webcrypto: Crypto }>("node:crypto");
    Object.defineProperty(globalThis.crypto, "subtle", { value: webcrypto.subtle, configurable: true });
}

// jsdom does not implement native dialog lifecycle or its initial focus step.
if (!HTMLDialogElement.prototype.showModal) {
    HTMLDialogElement.prototype.showModal = function () {
        this.open = true;
        this.querySelector<HTMLElement>("[autofocus], input:not([disabled]), button:not([disabled]), [tabindex]")?.focus();
    };
    HTMLDialogElement.prototype.close = function () { this.open = false; };
}

// structuredClone polyfill (CampaignCreatePage uses it)
if (typeof globalThis.structuredClone === "undefined") {
    globalThis.structuredClone = (obj: unknown) =>
        JSON.parse(JSON.stringify(obj));
}

// EventSource mock (useSSE hook)
class MockEventSource {
    url: string;
    onopen: (() => void) | null = null;
    onmessage: ((e: MessageEvent) => void) | null = null;
    onerror: (() => void) | null = null;
    addEventListener = vi.fn();
    close = vi.fn();

    constructor(url: string) {
        this.url = url;
    }
}

Object.defineProperty(globalThis, "EventSource", {
    value: MockEventSource,
    writable: true,
});

// ResizeObserver mock
if (typeof globalThis.ResizeObserver === "undefined") {
    class MockResizeObserver {
        observe = vi.fn();
        unobserve = vi.fn();
        disconnect = vi.fn();
    }
    Object.defineProperty(globalThis, "ResizeObserver", {
        value: MockResizeObserver,
        writable: true,
    });
}

// localStorage polyfill (vitest 4 jsdom may not provide it)
if (typeof globalThis.localStorage === "undefined") {
    const store = new Map<string, string>();
    const storage = {
        getItem: (key: string) => store.get(key) ?? null,
        setItem: (key: string, value: string) => { store.set(key, value); },
        removeItem: (key: string) => { store.delete(key); },
        clear: () => { store.clear(); },
        get length() { return store.size; },
        key: (index: number) => [...store.keys()][index] ?? null,
    };
    Object.defineProperty(globalThis, "localStorage", {
        value: storage,
        writable: true,
    });
}

beforeEach(() => {
    localStorage.clear();
    sessionStorage.clear();
});

// Suppress jsdom requestSubmit warning
const originalError = console.error;
console.error = (...args: unknown[]) => {
    const msg = String(args[0]);
    if (msg.includes("Not implemented: HTMLFormElement.prototype.requestSubmit")) return;
    originalError.call(console, ...args);
};
