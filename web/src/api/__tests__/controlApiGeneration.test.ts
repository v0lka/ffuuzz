import { describe, expect, it, vi } from "vitest";
import { generateTypes } from "../../../scripts/control-api.mjs";
import generated from "../../types/control-api.generated.ts?raw";

const { readFileSync } = await vi.importActual<{ readFileSync: (path: string, encoding: string) => string }>("node:fs");
const { cwd } = await vi.importActual<{ cwd: () => string }>("node:process");
const source = readFileSync(`${cwd()}/../specs/contracts/control-api.openapi.json`, "utf8");

// Freshness is checked by normal tests as well as the build's --check command.
describe("backend-owned control API types", () => {
    it("matches the current backend OpenAPI document byte for byte", () => {
        expect(generateTypes(JSON.parse(source))).toBe(generated);
    });
    it("reflects required fields, nullable maps, enums, references and decimal strings", () => {
        const result = generateTypes({ components: { schemas: {
            Status: { type: "string", enum: ["RUNNING", "FINISHED"] },
            Example: { type: "object", required: ["status", "fields", "seed"], properties: {
                status: { $ref: "#/components/schemas/Status" },
                fields: { anyOf: [{ type: "object", additionalProperties: { type: "boolean" } }, { type: "null" }] },
                seed: { type: "string", pattern: "^-?[0-9]+$" },
                optional: { type: "array", items: { type: "string" } },
            } },
        } } });
        expect(result).toContain('export const statusValues = ["RUNNING","FINISHED"] as const;');
        expect(result).toContain('"fields": Record<string, boolean> | null;');
        expect(result).toContain('"status": Status;'); expect(result).toContain('"seed": string;');
        expect(result).toContain('"optional"?: Array<string>;');
    });
    it("keeps the current reproduction artifact seed a decimal string", () => {
        const artifact = JSON.parse(source).components.schemas.ReproductionArtifact;
        expect(artifact.properties.mutation_seed).toEqual({ type: "string", pattern: "^-?[0-9]+$" });
        expect(artifact.required).toContain("mutation_seed");
        expect(generated).toContain("export type ReproductionArtifact = {");
    });
    it("generates capture validation from the backend schema alongside its type", () => {
        expect(generated).toContain("export function isCaptureStatus(value: unknown): value is CaptureStatus");
        expect(generated).toContain('Number.isSafeInteger(value["in_flight"])');
        const document = JSON.parse(source);
        document.components.schemas.CaptureStatus.properties.available.type = "string";
        const changed = generateTypes(document);
        expect(changed).toContain('typeof value["available"] === "string"');
        expect(changed).not.toBe(generated);
    });
    it("changes output when the backend's enum or field type changes", () => {
        const document = JSON.parse(source);
        document.components.schemas.CampaignStatus.enum.push("FUTURE");
        expect(generateTypes(document)).not.toBe(generated);
    });
    it("generates field guards for compatible analysis fields without imposing their modern severity on history", () => {
        const document = JSON.parse(source);
        document.components.schemas.LLMAnalysis.properties.confidence.type = "string";
        const changed = generateTypes(document);
        expect(changed).toContain("export const llmAnalysisFields = {");
        expect(changed).toContain('"confidence": (value: unknown): value is LLMAnalysis["confidence"] => (typeof value === "string")');
        expect(changed).toContain("export function isTLSView(value: unknown): value is TLSView");
    });
    // All adopted field maps must follow changes to their backend-owned representation.
    it.each([
        ["AnomalyConfig", "anomalyConfigFields", "reflection_marker"],
        ["ConfigResponse", "configResponseFields", "api_address"],
        ["CertCacheView", "certCacheFields", "cert_dir"],
        ["LLMView", "llmViewFields", "model"],
        ["GRPCCampaign", "grpcCampaignFields", "method"],
        ["CrawlJob", "crawlJobFields", "target_url"],
    ])("keeps %s field guards current", (schema, exported, field) => {
        const document = JSON.parse(source);
        document.components.schemas[schema].properties[field].type = "boolean";
        const map = generateTypes(document).split(`export const ${exported} = {`)[1]!.split("};")[0]!;
        expect(map.split("\n").find(line => line.includes(`\"${field}\":`))).toContain('typeof value === "boolean"');
    });
    it("keeps decoder-only request shapes out of public TypeScript exports", () => {
        const result = generateTypes({ components: { schemas: {
            CampaignLimits: { type: "object", properties: { sequence_share: { type: "number" } } },
            CampaignLimitsRequestShape: { type: "object", properties: { sequence_share: { type: "number" } } },
        } } });
        expect(result).toContain("export type CampaignLimits =");
        expect(result).not.toContain("CampaignLimitsRequestShape");
        expect(generated).not.toMatch(/export type \w+RequestShape\b/);
    });
    it("validates unconstrained maps and arrays without unused callback parameters", () => {
        const result = generateTypes({ components: { schemas: { Operation: {
            type: "object", required: ["features", "items"], properties: {
                features: { type: "object", additionalProperties: {} }, items: { type: "array", items: true },
            },
        } } } });
        expect(result).toContain('isControlWireObject(value["features"])');
        expect(result).toContain('Array.isArray(value["items"])');
        expect(result).not.toContain(".every(item => true)");
    });
    it("preserves a false JSON schema as an impossible value in runtime guards", () => {
        const result = generateTypes({ components: { schemas: { Operation: {
            type: "object", required: ["impossible"], properties: { impossible: false },
        } } } });
        expect(result).toContain('"impossible": never;');
        expect(result).toContain("isControlWireObject(value) && false");
    });
    it.each([
        { Missing: { $ref: "#/components/schemas/DoesNotExist" } },
        { Unsupported: { type: "new-kind" } },
    ])("rejects unsupported schema input instead of silently inventing a type", schemas => {
        expect(() => generateTypes({ components: { schemas } })).toThrow();
    });
});
