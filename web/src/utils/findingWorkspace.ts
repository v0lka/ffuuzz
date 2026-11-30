export const findingWorkspaceTabs = [
    { id: "evidence", label: "Evidence" },
    { id: "reproduction", label: "Reproduction" },
    { id: "assessment", label: "Assessment" },
    { id: "history", label: "History" },
] as const;

export type FindingWorkspaceTab = (typeof findingWorkspaceTabs)[number]["id"];

// Explicit panels win; without one, anchors take priority over saved assessment IDs.
export function findingWorkspace(search: string, hash: string): FindingWorkspaceTab {
    const params = new URLSearchParams(search);
    return (
        findingWorkspaceTabs.find((tab) => tab.id === params.get("tab"))?.id ??
        (hash === "#artifact"
            ? "evidence"
            : hash === "#review" || params.get("analysis_id")
              ? "assessment"
              : "evidence")
    );
}
