import { useRef, useState, type ReactNode } from "react";

interface Props<T> {
    items: T[];
    label: string;
    height: number;
    rowHeight: number;
    itemKey: (item: T) => string;
    renderItem: (item: T, index: number) => ReactNode;
}

// Only genuinely large in-memory collections use a fixed-height rendering window.
export function WindowedList<T>({ items, label, height, rowHeight, itemKey, renderItem }: Props<T>) {
    const container = useRef<HTMLDivElement>(null);
    const [scrollTop, setScrollTop] = useState(0);
    const windowed = items.length > 1000;
    const maxScroll = Math.max(0, items.length * rowHeight - height);
    const offset = Math.min(scrollTop, maxScroll);
    const start = windowed ? Math.max(0, Math.floor(offset / rowHeight) - 8) : 0;
    const end = windowed ? Math.min(items.length, Math.ceil((offset + height) / rowHeight) + 8) : items.length;

    return (
        <div>
            {windowed && (
                <p className="text-xs opacity-70 mb-2">
                    Scroll or use Page Up / Page Down to browse all {items.length.toLocaleString()} items.
                </p>
            )}
            <div
                ref={container}
                role="list"
                aria-label={label}
                tabIndex={0}
                className="overflow-y-auto overflow-x-hidden min-w-0"
                style={{ maxHeight: height, height: windowed ? height : undefined }}
                onScroll={(event) => setScrollTop(event.currentTarget.scrollTop)}
                onKeyDown={(event) => {
                    // Native controls keep their own keys; the scroll area supports keyboard browsing.
                    if (event.target !== event.currentTarget || !container.current) return;
                    const delta =
                        event.key === "PageDown"
                            ? height
                            : event.key === "PageUp"
                              ? -height
                              : event.key === "ArrowDown"
                                ? rowHeight
                                : event.key === "ArrowUp"
                                  ? -rowHeight
                                  : null;
                    if (delta === null && event.key !== "Home" && event.key !== "End") return;
                    event.preventDefault();
                    const next =
                        event.key === "Home"
                            ? 0
                            : event.key === "End"
                              ? container.current.scrollHeight
                              : container.current.scrollTop + (delta ?? 0);
                    container.current.scrollTop = next;
                    setScrollTop(Math.max(0, Math.min(next, maxScroll)));
                }}
            >
                <div style={windowed ? { height: items.length * rowHeight, position: "relative" } : undefined}>
                    {items.slice(start, end).map((item, index) => (
                        <div
                            key={itemKey(item)}
                            role="listitem"
                            aria-posinset={start + index + 1}
                            aria-setsize={items.length}
                            style={
                                windowed
                                    ? {
                                          position: "absolute",
                                          top: (start + index) * rowHeight,
                                          height: rowHeight,
                                          left: 0,
                                          right: 0,
                                      }
                                    : undefined
                            }
                        >
                            {renderItem(item, start + index)}
                        </div>
                    ))}
                </div>
            </div>
        </div>
    );
}
