import type { ReactNode } from "react";
import { LoadingSpinner } from "./LoadingSpinner";
import { Pagination } from "./Pagination";

interface Props {
    offset: number;
    limit: number;
    maxOffset?: number;
    count: number;
    isLoading: boolean;
    error?: ReactNode;
    empty: ReactNode;
    children: ReactNode;
    onPageChange: (offset: number) => void;
}

// Backwards navigation survives empty, loading and failed pages; queries stay with each page.
export function PaginatedResults({
    offset,
    limit,
    maxOffset,
    count,
    isLoading,
    error,
    empty,
    children,
    onPageChange,
}: Props) {
    return (
        <>
            {error || (isLoading ? <LoadingSpinner /> : count > 0 ? children : empty)}
            {(offset > 0 || count > 0) && (
                <Pagination
                    offset={offset}
                    limit={limit}
                    maxOffset={maxOffset}
                    hasMore={!isLoading && !error && count === limit}
                    onPageChange={onPageChange}
                />
            )}
        </>
    );
}
