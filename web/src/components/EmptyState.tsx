import type { ReactNode } from "react";

interface Props {
    icon?: ReactNode;
    title: string;
    description?: string;
    action?: ReactNode;
}

export function EmptyState({ icon, title, description, action }: Props) {
    return (
        <div className="ff-empty-state">
            {icon && (
                <div className="mb-4 text-4xl text-primary opacity-70" aria-hidden="true">
                    {icon}
                </div>
            )}
            <h3 className="text-lg font-semibold">{title}</h3>
            {description && <p className="text-sm mt-2 max-w-xl opacity-75 break-words">{description}</p>}
            {action && <div className="mt-4">{action}</div>}
        </div>
    );
}
