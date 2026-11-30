import { describe, expect, it } from "vitest";
import { useState } from "react";
import { fireEvent, render, screen, within } from "@testing-library/react";
import { WindowedList } from "../WindowedList";

const items = Array.from({ length: 2200 }, (_, index) => `seed-${index}`);
function Choices({ values = items }: { values?: string[] }) {
    const [selected, setSelected] = useState<string[]>([]);
    return <WindowedList items={values} label="Seeds" height={240} rowHeight={48} itemKey={value => value} renderItem={value => <label>{value}<input aria-label={value} type="checkbox" checked={selected.includes(value)} onChange={() => setSelected(old => old.includes(value) ? old.filter(id => id !== value) : [...old, value])} /></label>} />;
}

describe("large in-memory choices", () => {
    it("bounds mounted rows, reaches the tail and preserves selection outside the window", () => {
        render(<Choices />);
        const list = screen.getByRole("list", { name: "Seeds" });
        expect(within(list).getAllByRole("listitem").length).toBeLessThan(30);
        fireEvent.click(screen.getByRole("checkbox", { name: "seed-0" }));
        fireEvent.scroll(list, { target: { scrollTop: 2200 * 48 - 240 } });
        expect(screen.queryByRole("checkbox", { name: "seed-0" })).toBeNull();
        expect(screen.getByRole("checkbox", { name: "seed-2199" })).toBeInTheDocument();
        const rows = within(list).getAllByRole("listitem");
        expect(rows[rows.length - 1]).toHaveAttribute("aria-posinset", "2200");
        fireEvent.scroll(list, { target: { scrollTop: 0 } });
        expect(screen.getByRole("checkbox", { name: "seed-0" })).toBeChecked();
    });

    it("supports keyboard browsing and clamps a shrinking list to real rows", () => {
        const view = render(<Choices />);
        const list = screen.getByRole("list", { name: "Seeds" });
        Object.defineProperty(list, "scrollHeight", { value: items.length * 48 });
        fireEvent.keyDown(list, { key: "End" });
        expect(screen.getByRole("checkbox", { name: "seed-2199" })).toBeInTheDocument();
        view.rerender(<Choices values={items.slice(0, 1050)} />);
        expect(screen.getByRole("checkbox", { name: "seed-1049" })).toBeInTheDocument();
        fireEvent.keyDown(list, { key: "Home" });
        expect(screen.getByRole("checkbox", { name: "seed-0" })).toBeInTheDocument();
        fireEvent.keyDown(list, { key: "PageDown" });
        expect(list.scrollTop).toBe(240);
    });

    it("keeps small paged collections fully rendered", () => {
        render(<Choices values={items.slice(0, 50)} />);
        expect(screen.getAllByRole("checkbox")).toHaveLength(50);
        expect(screen.queryByText(/Page Up/)).toBeNull();
    });
});
