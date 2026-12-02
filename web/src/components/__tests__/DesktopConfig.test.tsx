import { expect, it, vi } from "vitest";
import { render, screen, fireEvent } from "@/test/test-utils";
import ConfigForm from "@/components/ConfigForm";
import { configFixture } from "@/test/config-fixtures";
import { APIAccess } from "@/components/APIAccess";

vi.mock("@/desktop", () => ({ isDesktop: () => true }));

it("does not ask desktop users to enter or replace the managed API credential", () => {
    render(<APIAccess />, { initialEntries: ["/ui"] });
    expect(screen.getByText("Local connection managed by FFUUZZ")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /API access/ })).toBeNull();
    expect(screen.queryByLabelText("API token")).toBeNull();
});

it("keeps managed database and UI addresses out of the editor and settings patches", () => {
    const onSave = vi.fn();
    render(<ConfigForm config={{ ...configFixture, database_uri: "postgres://private:credential@socket/database" }} isPending={false} submitError={null} onSave={onSave} />, { initialEntries: ["/ui"] });
    expect(screen.queryByLabelText("PostgreSQL URI")).toBeNull();
    expect(screen.queryByLabelText("API Address")).toBeNull();
    expect(screen.queryByLabelText("Artifact Directory")).toBeNull();
    expect(screen.queryByLabelText("Cert Directory")).toBeNull();
    expect(screen.queryByLabelText("Memory Only")).toBeNull();
    expect(screen.queryByDisplayValue(/private:credential/)).toBeNull();
    expect(screen.getByText(/FFUUZZ manages its own local PostgreSQL/)).toBeInTheDocument();
    fireEvent.change(screen.getByLabelText("Process workers"), { target: { value: "9" } });
    fireEvent.click(screen.getByRole("button", { name: "Save Configuration" }));
    expect(onSave).toHaveBeenCalledWith({ expected_revision: configFixture.revision, runtime: { max_workers: 9 } });
});
