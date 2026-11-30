import type {
    AddRecordingsResponse,
    ConfigSaveResponse,
    DeleteByPrefixResponse,
    ImportResult,
    LLMAnalysis,
    ReproduceResponse,
} from "@/types/api";
import { analysis } from "./schemas";
import {
    isAddedRecordingsView,
    isDeletedRecordingsView,
    isImportResult,
    isMessageView,
    isReproductionAcceptedView,
} from "@/types/control-api.generated";
import { decoder, refine } from "./validation";

// Mutations validate their acknowledgements before any UI cache is invalidated.
export const readAddedRecordings = decoder<AddRecordingsResponse>(
    "added recordings",
    refine(isAddedRecordingsView, (row) => row.added >= 0),
);
export const readDeletedRecordings = decoder<DeleteByPrefixResponse>(
    "deleted recordings",
    refine(isDeletedRecordingsView, (row) => row.deleted >= 0),
);
export const readConfigSave = decoder<ConfigSaveResponse>("saved configuration", isMessageView);
export const readAnalysis = decoder<LLMAnalysis>("finding analysis", analysis);
export const readReproduce = decoder<ReproduceResponse>(
    "reproduction acceptance",
    refine(
        isReproductionAcceptedView,
        (row) => !!row.finding_id && row.reproduce_status === "ENQUEUED" && row.runs >= 1 && row.runs <= 20,
    ),
);
export const readImportResult = decoder<ImportResult>(
    "recording import",
    refine(
        isImportResult,
        (row) =>
            [row.imported, row.skipped, row.failed, row.total, row.filtered ?? 0, row.source_entries ?? 0].every(
                (count) => count >= 0,
            ) &&
            [row.session_ids, row.skipped_session_ids].every((ids) => ids === null || ids.every((id) => id.length > 0)),
    ),
);
