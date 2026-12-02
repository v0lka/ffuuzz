import { useRef, useState } from "react";
import { Bell } from "lucide-react";
import {
    disableNotifications,
    dismissNotifications,
    enableNotifications,
    useNotificationState,
} from "@/utils/notifications";

export function NotificationControls() {
    const state = useNotificationState();
    const [pending, setPending] = useState(false);
    const [expanded, setExpanded] = useState(false);
    const toggle = useRef<HTMLButtonElement>(null);
    return (
        <section aria-label="Notifications" className="ff-notifications text-xs min-w-0">
            <button
                ref={toggle}
                type="button"
                className="btn btn-ghost btn-sm ff-utility-toggle"
                aria-label="Notification settings"
                aria-expanded={expanded}
                onClick={() => setExpanded((value) => !value)}
            >
                <Bell size={15} aria-hidden="true" />
                <span>Notifications</span>
                {state.notices.length > 0 ? (
                    <span className="badge badge-primary badge-sm">{state.notices.length}</span>
                ) : (
                    <span className="opacity-70">{state.enabled ? "On" : "Off"}</span>
                )}
            </button>
            {expanded && (
                <div
                    className="ff-utility-panel space-y-3"
                    onKeyDown={(event) => {
                        if (event.key === "Escape") {
                            setExpanded(false);
                            toggle.current?.focus();
                        }
                    }}
                >
                    <p>
                        Run completion and new confirmed Critical findings for observed campaigns while this page is
                        open.
                    </p>
                    <p role="status">{state.message}</p>
                    <button
                        type="button"
                        className="btn btn-outline btn-sm"
                        disabled={pending}
                        onClick={() => {
                            if (state.enabled) {
                                disableNotifications();
                                return;
                            }
                            setPending(true);
                            void enableNotifications().finally(() => setPending(false));
                        }}
                    >
                        {pending
                            ? "Enabling notifications…"
                            : state.enabled
                              ? "Disable notifications"
                              : "Enable notifications"}
                    </button>
                </div>
            )}
            {state.notices.length > 0 && (
                <div aria-live="polite" className="ff-notification-notices">
                    <ul aria-label="In-app notifications" className="space-y-1">
                        {state.notices.map((notice) => (
                            <li key={notice.id}>
                                <strong>{notice.title}</strong> — {notice.body}
                            </li>
                        ))}
                    </ul>
                    <button type="button" className="btn btn-xs mt-2" onClick={dismissNotifications}>
                        Dismiss notifications
                    </button>
                </div>
            )}
        </section>
    );
}
