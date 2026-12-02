import { describe, it, expect } from "vitest";
import { render, screen } from "@/test/test-utils";
import { BodyViewer } from "@/components/BodyViewer";

// The test-utils MemoryRouter uses basename="/ui", so all render calls must
// provide an initial route that starts with the basename.
const ROUTE = { initialEntries: ["/ui"] };

describe("BodyViewer", () => {
    it("keeps an unavailable body distinct from a captured empty body", () => {
        render(<BodyViewer />, ROUTE);
        expect(screen.getByText("(body unavailable)")).toBeInTheDocument();
    });

    it("shows (empty body) when bodyB64 is empty string", () => {
        render(<BodyViewer bodyB64="" />, ROUTE);
        expect(screen.getByText("(empty body)")).toBeInTheDocument();
    });

    it("reports invalid base64 explicitly", () => {
        render(<BodyViewer bodyB64="!!not-valid-base64!!" />, ROUTE);
        expect(screen.getByText("(invalid body encoding)")).toBeInTheDocument();
    });

    it("shows literal JSON for valid JSON base64 input", () => {
        const b64 = btoa('{"hello":"world"}');
        render(<BodyViewer bodyB64={b64} />, ROUTE);
        // The pretty-printed JSON should appear in the document
        expect(screen.getByText(/"hello"/)).toBeInTheDocument();
        expect(screen.getByText(/"world"/)).toBeInTheDocument();
    });

    it("shows Body was truncated warning when truncated=true, and not when false or undefined", () => {
        const b64 = btoa('{"key":"value"}');

        // truncated=true → warning visible
        const { unmount } = render(<BodyViewer bodyB64={b64} truncated={true} />, ROUTE);
        expect(screen.getByText("Body was truncated")).toBeInTheDocument();
        unmount();

        // truncated=false → no warning
        render(<BodyViewer bodyB64={b64} truncated={false} />, ROUTE);
        expect(screen.queryByText("Body was truncated")).not.toBeInTheDocument();
        unmount();

        // truncated=undefined → no warning
        render(<BodyViewer bodyB64={b64} />, ROUTE);
        expect(screen.queryByText("Body was truncated")).not.toBeInTheDocument();
    });
    it.each(["Привет 🌍", '{"имя":"тест 🧪","город":"Москва"}'])("renders UTF-8 text and JSON: %s", text => {
        const encoded = btoa(String.fromCharCode(...new TextEncoder().encode(text)));
        const { container } = render(<BodyViewer bodyB64={encoded} />, ROUTE);
        const display = container.querySelector("code")?.textContent;
        expect(display).toBe(text);
    });

    it.each(["\x00\x01"])("shows binary fallback for nontext bytes", bytes => {
        render(<BodyViewer bodyB64={btoa(bytes)} />, ROUTE);
        expect(screen.getByText("(binary data)")).toBeInTheDocument();
    });

    it("reports incomplete UTF-8 without substituting replacement characters", () => {
        const bytes = new TextEncoder().encode("Привет 🌍");
        const encoded = btoa(String.fromCharCode(...bytes.slice(0, -1)));
        const { container } = render(<BodyViewer bodyB64={encoded} truncated />, ROUTE);
        expect(container.querySelector("code")).toBeNull();
        expect(screen.getByText("(invalid body encoding)")).toBeInTheDocument();
        expect(screen.getByText("Body was truncated")).toBeInTheDocument();
    });

    it.each([undefined, "", "%%%", btoa("\x00"), btoa("\xf0\x9f\x8c")])("shows truncation for every representation (%#)", bodyB64 => {
        render(<BodyViewer bodyB64={bodyB64} truncated />, ROUTE);
        expect(screen.getByText("Body was truncated")).toBeInTheDocument();
    });

    it.each(['{"n":9007199254740993}', '{"n":1,"n":2}', '{"n":-0,"d":1.00,"e":1e+03}', ' { "escape":"\\u0061", "html":"<img src=x onerror=alert(1)>" }\r\n', '\ufeff{"n":1}'])("preserves exact captured characters (%#)", text => {
        const encoded = btoa(String.fromCharCode(...new TextEncoder().encode(text)));
        const { container } = render(<BodyViewer bodyB64={encoded} />, ROUTE);
        expect(container.querySelector("code")?.textContent).toBe(text); expect(container.querySelector("img")).toBeNull();
    });
});
