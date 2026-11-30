import { Link } from "react-router-dom";

export function TrafficNextSteps() {
    return (
        <aside className="ff-next-steps" aria-label="After traffic capture">
            <div>
                <h2 className="font-semibold text-sm">What's next?</h2>
                <p className="text-sm opacity-75 mt-1">
                    Open your saved requests, inspect their contents, and choose the inputs for testing.
                </p>
            </div>
            <Link to="/recordings" className="btn btn-outline btn-sm">
                View saved requests
            </Link>
        </aside>
    );
}
