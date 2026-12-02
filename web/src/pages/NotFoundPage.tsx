import { Link } from "react-router-dom";

export default function NotFoundPage() {
    return (
        <div className="ff-service-state min-h-[50vh]">
            <p className="ff-page-eyebrow">WORKSPACE / PAGE NOT FOUND</p>
            <p className="text-7xl font-bold text-primary opacity-60 mb-4" aria-hidden="true">
                404
            </p>
            <h1 className="text-2xl font-bold">Page not found</h1>
            <p className="text-sm mt-3 max-w-lg opacity-75">
                This address does not match a page in FFUUZZ. Open Overview to continue.
            </p>
            <Link to="/" className="btn btn-primary btn-sm mt-6">
                Go to Overview
            </Link>
        </div>
    );
}
