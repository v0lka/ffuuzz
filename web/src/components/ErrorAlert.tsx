import { AlertCircle } from "lucide-react";

interface Props {
    message: string;
    requestId?: string;
}

export function ErrorAlert({ message, requestId }: Props) {
    return (
        <div role="alert" className="ff-error-alert">
            <AlertCircle size={20} className="text-error shrink-0 mt-0.5" aria-hidden="true" />
            <div className="min-w-0">
                <p className="text-sm [overflow-wrap:anywhere]">{message}</p>
                {requestId && <p className="text-xs font-mono opacity-75 mt-2 break-all">Request ID: {requestId}</p>}
            </div>
        </div>
    );
}
