import { useMutation, useQueryClient, type QueryKey } from "@tanstack/react-query";
import { updateCampaign } from "@/api/campaigns";
import type { Campaign } from "@/types/api";
import { queryKeys } from "./queries";

export const campaignRenameKey = ["campaigns", "rename"] as const;

// Only the reversible display name changes before the server confirms the edit.
export function useRenameCampaign(id: string) {
    const client = useQueryClient();
    const detail = queryKeys.campaigns.detail(id);
    const lists = ["campaigns", "list"];
    const patch = (key: QueryKey, expected: string, name: string) => {
        if (key[1] === "detail")
            client.setQueryData<Campaign>(key, (old) => (old?.name === expected ? { ...old, name } : old));
        else
            client.setQueryData<Campaign[]>(key, (old) =>
                old?.map((campaign) =>
                    campaign.id === id && campaign.name === expected ? { ...campaign, name } : campaign,
                ),
            );
    };
    return useMutation({
        mutationKey: [...campaignRenameKey, id],
        mutationFn: (name: string) => updateCampaign(id, { name }),
        retry: false,
        scope: { id: `rename-campaign:${id}` },
        onMutate: async (name) => {
            await Promise.all([
                client.cancelQueries({ queryKey: detail, exact: true }),
                client.cancelQueries({ queryKey: lists }),
            ]);
            const previous: { key: QueryKey; name: string }[] = [];
            const campaign = client.getQueryData<Campaign>(detail);
            if (campaign) previous.push({ key: detail, name: campaign.name });
            for (const [key, values] of client.getQueriesData<Campaign[]>({ queryKey: lists })) {
                const value = values?.find((item) => item.id === id);
                if (value) previous.push({ key, name: value.name });
            }
            for (const value of previous) patch(value.key, value.name, name);
            return previous;
        },
        // Roll back only our name; concurrent status and counter updates must survive.
        onError: (_error, name, previous) => {
            for (const value of previous ?? []) patch(value.key, name, value.name);
        },
        onSuccess: (saved, name, previous) => {
            for (const value of previous ?? []) patch(value.key, name, saved.name);
        },
        onSettled: () =>
            Promise.all([
                client.invalidateQueries({ queryKey: detail, exact: true }),
                client.invalidateQueries({ queryKey: lists }),
                client.invalidateQueries({ queryKey: ["campaigns", "choices"] }),
            ]),
    });
}
