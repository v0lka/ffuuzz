import { Link } from "react-router-dom";
import { AutopilotFrog } from "./AutopilotFrog";

export function TrafficWelcome() {
    return (
        <section aria-labelledby="ff-traffic-welcome" className="ff-traffic-welcome">
            <AutopilotFrog className="ff-welcome-lemur" />
            <div className="min-w-0 space-y-2">
                <p className="ff-welcome-ready">Ready to work</p>
                <h2 id="ff-traffic-welcome" className="text-xl font-bold">
                    Collect your first traffic
                </h2>
                <p className="text-sm">Save requests from a site, then choose what to test in a campaign.</p>
                <div className="ff-page-actions">
                    <Link className="btn btn-primary btn-sm" to="/recordings?capture=browser">
                        Set up test browser
                    </Link>
                    <Link className="btn btn-outline btn-sm" to="/recordings?capture=import">
                        Import a file
                    </Link>
                    <Link className="btn btn-ghost btn-sm" to="/crawl">
                        Set up automatic crawl
                    </Link>
                </div>
            </div>
        </section>
    );
}
