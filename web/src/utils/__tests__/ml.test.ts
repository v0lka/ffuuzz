import { describe, expect, it } from "vitest";
import { defaultMLConfig, mlConfigError, resolveMLConfig } from "@/utils/ml";
import type { CampaignMLConfig } from "@/types/ml";

describe("ML campaign drafts", () => {
    it("defaults old campaigns to both detectors off and preserves seed zero and extension fields", () => {
        expect(resolveMLConfig()).toEqual(defaultMLConfig);
        const saved = { isolation_forest: { enabled: true, seed: 0, future_setting: 7 }, future_setting: { keep: true } };
        const result = resolveMLConfig(saved);
        expect(result).toMatchObject({ isolation_forest: { seed: 0, threshold: .65, training_samples: 64, future_setting: 7 }, future_setting: { keep: true } });
        expect(saved.isolation_forest).not.toHaveProperty("threshold");
    });
    it.each<CampaignMLConfig>([
        { isolation_forest: { enabled: true, training_samples: 31 } }, { isolation_forest: { enabled: true, training_samples: 129 } }, { isolation_forest: { enabled: true, training_samples: 32.5 } },
        { isolation_forest: { enabled: true, threshold: .49 } }, { isolation_forest: { enabled: true, threshold: .951 } }, { isolation_forest: { enabled: true, threshold: NaN } },
        { isolation_forest: { enabled: true, seed: -1 } }, { isolation_forest: { enabled: true, seed: 2147483648 } }, { isolation_forest: { enabled: true, seed: .5 } },
        { embeddings: { enabled: true, threshold: .049 } }, { embeddings: { enabled: true, threshold: 1.51 } }, { embeddings: { enabled: true, threshold: Infinity } },
        { embeddings: { enabled: true }, max_control_requests: 31 }, { embeddings: { enabled: true }, max_control_requests: 100001 }, { isolation_forest: { enabled: true }, max_control_requests: 32.5 },
    ])("rejects invalid enabled detector settings %j", config => expect(mlConfigError(config)).toBeTruthy());
    it.each<CampaignMLConfig>([{}, { isolation_forest: { enabled: true } }, { embeddings: { enabled: true } }, { isolation_forest: { enabled: true, seed: 0, training_samples: 32, threshold: .5 }, embeddings: { enabled: true, threshold: .05 }, max_control_requests: 32 }, { isolation_forest: { enabled: true, seed: 2147483647, training_samples: 128, threshold: .95 }, embeddings: { enabled: true, threshold: 1.5 }, max_control_requests: 100000 }])("accepts defaults and inclusive boundaries %j", config => expect(mlConfigError(config)).toBeNull());
});
