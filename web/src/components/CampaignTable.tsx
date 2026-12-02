import { Link } from "react-router-dom";
import type { Campaign } from "@/types/api";
import { CampaignStatusBadge } from "./StatusBadge";
import { TimeAgo } from "./TimeAgo";

// Both campaign lists show the same counters while choosing their own time column.
export function CampaignTable({
    campaigns,
    timeField = "created_at",
}: {
    campaigns: Campaign[];
    timeField?: "created_at" | "started_at";
}) {
    return (
        <div className="ff-data-table min-w-0 w-full overflow-x-auto">
            <table className="table table-sm min-w-[40rem]" aria-label="Campaigns">
                <thead>
                    <tr>
                        <th className="w-[40%] min-w-52">Name</th>
                        <th>Status</th>
                        <th className="text-right">Tests</th>
                        <th className="text-right">Findings</th>
                        <th>{timeField === "created_at" ? "Created" : "Started"}</th>
                    </tr>
                </thead>
                <tbody>
                    {campaigns.map((campaign) => (
                        <tr key={campaign.id} className="hover">
                            <td>
                                <Link
                                    to={`/campaigns/${campaign.id}`}
                                    className="link link-primary block max-w-xl font-semibold [overflow-wrap:anywhere]"
                                >
                                    {campaign.name}
                                </Link>
                            </td>
                            <td className="whitespace-nowrap">
                                <CampaignStatusBadge status={campaign.status} />
                            </td>
                            <td className="font-mono tabular-nums text-right">{campaign.progress?.tests_done ?? 0}</td>
                            <td className="font-mono tabular-nums text-right">
                                {campaign.progress?.findings_total ?? 0}
                            </td>
                            <td className="whitespace-nowrap text-xs">
                                {campaign[timeField] ? <TimeAgo date={campaign[timeField]} /> : "-"}
                            </td>
                        </tr>
                    ))}
                </tbody>
            </table>
        </div>
    );
}
