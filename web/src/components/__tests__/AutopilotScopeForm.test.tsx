import { expect, it, vi } from "vitest";
import { fireEvent, render, screen } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { AutopilotScopeForm } from "@/components/AutopilotForm";
import { autopilotFixture } from "@/test/autopilot-fixtures";
vi.mock("@/hooks/queries", () => ({
    useRecordingChoices: () => ({
        data: {
            pages: [
                [
                    {
                        id: "synthetic-recording",
                        target: { scheme: "https", host: "fixture.invalid", port: 443, path: "/api" },
                        kind: "scenario",
                        entry_count: 1,
                    },
                ],
            ],
        },
        isPending: false,
        hasNextPage: false,
    }),
}));
it("keeps the draft revision pinned and requires explicit reload after saved settings change", () => {
    const initial = autopilotFixture(3);
    initial.scope!.allow_fuzzing = true;
    initial.scope!.targets[0]!.allow_paths = ["/"];
    const save = vi.fn();
    const view = render(
        <MemoryRouter>
            <AutopilotScopeForm snapshot={initial} locked={false} onSubmit={save} />
        </MemoryRouter>,
    );
    fireEvent.click(screen.getByLabelText("Use recording synthetic-recording"));
    const restricted = structuredClone(initial);
    restricted.task.revision = 4;
    restricted.scope!.allow_fuzzing = false;
    restricted.scope!.targets[0]!.allow_paths = ["/safe/"];
    view.rerender(
        <MemoryRouter>
            <AutopilotScopeForm snapshot={restricted} locked={false} onSubmit={save} />
        </MemoryRouter>,
    );
    fireEvent.submit(screen.getByRole("form", { name: "Task scope and inputs" }));
    expect(save).not.toHaveBeenCalled();
    expect(screen.getByRole("alert")).toHaveTextContent("saved settings have changed");
    fireEvent.click(screen.getByRole("button", { name: "Reload saved settings" }));
    expect(screen.getByLabelText("Allow Fuzzer HTTP checks")).not.toBeChecked();
    expect(screen.getByRole("button", { name: "Save inputs and scope" })).toBeDisabled();
    fireEvent.click(screen.getByLabelText("Use recording synthetic-recording"));
    fireEvent.submit(screen.getByRole("form", { name: "Task scope and inputs" }));
    expect(save).toHaveBeenCalledOnce();
    const sent = save.mock.calls[0]![0];
    expect(sent.expected_revision).toBe(4);
    expect(sent.scope.allow_fuzzing).toBe(false);
    expect(sent.scope.targets[0].allow_paths).toEqual(["/safe/"]);
    // The same reload path remains usable after the form's own successful save.
    const saved = structuredClone(restricted);
    saved.task.revision = 5;
    view.rerender(
        <MemoryRouter>
            <AutopilotScopeForm snapshot={saved} locked={false} onSubmit={save} />
        </MemoryRouter>,
    );
    fireEvent.click(screen.getByRole("button", { name: "Reload saved settings" }));
    fireEvent.click(screen.getByLabelText("Use recording synthetic-recording"));
    fireEvent.submit(screen.getByRole("form", { name: "Task scope and inputs" }));
    expect(save.mock.calls[1]![0].expected_revision).toBe(5);
});

it.each(["allowed", "excluded"])("preserves literal commas in %s path prefixes", (kind) => {
    const initial = autopilotFixture();
    const save = vi.fn();
    render(<MemoryRouter><AutopilotScopeForm snapshot={initial} locked={false} onSubmit={save} /></MemoryRouter>);
    fireEvent.click(screen.getByLabelText("Use recording synthetic-recording"));
    fireEvent.change(screen.getByLabelText(`Target 1 ${kind} paths`), {
        target: { value: "/api,/admin\n /other,part " },
    });
    // An unrelated change must not reinterpret a saved comma as a separator.
    fireEvent.click(screen.getByLabelText("Allow Fuzzer HTTP checks"));
    fireEvent.submit(screen.getByRole("form", { name: "Task scope and inputs" }));
    expect(save).toHaveBeenCalledOnce();
    const field = kind === "allowed" ? "allow_paths" : "exclude_paths";
    expect(save.mock.calls[0]![0].scope.targets[0][field]).toEqual(["/api,/admin", "/other,part"]);
    expect(save.mock.calls[0]![0].expected_revision).toBe(3);
});

it("keeps saved comma paths through synchronization while methods retain comma input", () => {
    const initial = autopilotFixture();
    initial.scope!.targets[0]!.allow_paths = ["/api,/admin"];
    initial.scope!.targets[0]!.exclude_paths = ["/private,part"];
    const save = vi.fn();
    render(<MemoryRouter><AutopilotScopeForm snapshot={initial} locked={false} onSubmit={save} /></MemoryRouter>);
    fireEvent.click(screen.getByLabelText("Use recording synthetic-recording"));
    fireEvent.change(screen.getByLabelText("Target 1 methods"), { target: { value: "get,post\n head" } });
    expect(screen.getByLabelText("Target 1 allowed paths")).toHaveValue("/api,/admin");
    expect(screen.getByLabelText("Target 1 excluded paths")).toHaveValue("/private,part");
    fireEvent.submit(screen.getByRole("form", { name: "Task scope and inputs" }));
    expect(save.mock.calls[0]![0].scope.targets[0]).toMatchObject({
        allow_paths: ["/api,/admin"], exclude_paths: ["/private,part"], methods: ["GET", "POST", "HEAD"],
    });
});
