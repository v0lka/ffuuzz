import { useState } from "react";
import { expect, it } from "vitest";
import { fireEvent, render, screen } from "@/test/test-utils";
import { RecordingPicker } from "../RecordingPicker";
import { recordingFixture } from "@/test/api-fixtures";
import type { RecordingSession } from "@/types/api";

const rows: RecordingSession[] = [
    { ...recordingFixture, id: "items-recording", entry_count: 1, target: { ...recordingFixture.target, path: "/api/items" } },
    { ...recordingFixture, id: "orders-recording", source: "har", entry_count: 1, target: { ...recordingFixture.target, host: "shop.example", path: "/api/orders" } },
];

function Choices({ recordings = rows }: { recordings?: RecordingSession[] }) {
    const [selected, setSelected] = useState<string[]>([]);
    return <RecordingPicker recordings={recordings} selectedIDs={selected} label="Test recording choices" onToggle={id => setSelected(previous => previous.includes(id) ? previous.filter(value => value !== id) : [...previous, id])} />;
}

it("searches only loaded metadata and keeps selected IDs when results or loaded pages change", () => {
    const view = render(<Choices />, { initialEntries: ["/ui"] });
    fireEvent.click(screen.getByRole("checkbox", { name: /items-recording/ }));
    const search = screen.getByRole("searchbox", { name: "Search loaded recordings" });
    fireEvent.change(search, { target: { value: "SHOP orders HAR" } });
    expect(screen.getByRole("checkbox", { name: /orders-recording/ })).not.toBeChecked();
    expect(screen.queryByRole("checkbox", { name: /items-recording/ })).toBeNull();
    expect(screen.getByRole("status")).toHaveTextContent("Showing 1 of 2 loaded recordings · selected 1");
    expect(screen.getByRole("status")).toHaveTextContent("1 selected recording(s) are hidden");
    fireEvent.click(screen.getByRole("checkbox", { name: /orders-recording/ }));
    view.rerender(<Choices recordings={[...rows, { ...rows[0]!, id: "new-loaded-page" }]} />);
    expect(search).toHaveValue("SHOP orders HAR");
    expect(screen.getByRole("status")).toHaveTextContent("Showing 1 of 3 loaded recordings · selected 2");
    fireEvent.change(search, { target: { value: "" } });
    expect(screen.getByRole("checkbox", { name: /items-recording/ })).toBeChecked();
    expect(screen.getByRole("checkbox", { name: /orders-recording/ })).toBeChecked();
    expect(screen.getByText(/Search covers loaded recordings only/)).toBeInTheDocument();
});

it("keeps an empty search distinct from having no recordings loaded", () => {
    render(<Choices />, { initialEntries: ["/ui"] });
    fireEvent.change(screen.getByRole("searchbox"), { target: { value: "not-in-loaded-pages" } });
    expect(screen.getByText(/No loaded recordings match this search/)).toBeInTheDocument();
    expect(screen.getByRole("status")).toHaveTextContent("Showing 0 of 2 loaded recordings");
});
