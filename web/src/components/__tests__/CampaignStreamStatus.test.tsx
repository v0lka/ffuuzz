import { describe, expect, it, vi } from "vitest";
import { fireEvent, render, screen } from "@testing-library/react";
import { CampaignStreamStatus } from "../CampaignStreamStatus";

describe("live update connection feedback", () => {
    it("offers an explicit observation-only Retry while automatic recovery is waiting", () => {
        const retry = vi.fn();
        render(<CampaignStreamStatus phase="waiting" retryAt={Date.now() + 1000} onRetry={retry} />);
        expect(screen.getByRole("status")).toHaveTextContent("regular reads keep the page current");
        expect(screen.getByText(/Next automatic retry/)).toBeInTheDocument();
        expect(retry).not.toHaveBeenCalled();
        fireEvent.click(screen.getByRole("button", { name: "Retry live updates" }));
        expect(retry).toHaveBeenCalledOnce();
    });
    it.each(["connecting", "offline", "auth-required"] as const)("explains %s without allowing duplicate attempts", phase => {
        render(<CampaignStreamStatus phase={phase} retryAt={null} onRetry={vi.fn()} />);
        expect(screen.getByRole("status")).not.toBeEmptyDOMElement();
        expect(screen.getByRole("button")).toBeDisabled();
    });
    it.each(["live", "complete", "idle"] as const)("hides recovery controls when %s", phase => {
        render(<CampaignStreamStatus phase={phase} retryAt={null} onRetry={vi.fn()} />);
        expect(screen.queryByRole("button")).toBeNull();
    });
});
