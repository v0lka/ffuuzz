import { readFileSync, writeFileSync } from "node:fs";
import { pathToFileURL } from "node:url";

const source = new URL("../../specs/contracts/control-api.openapi.json", import.meta.url);
const destination = new URL("../src/types/control-api.generated.ts", import.meta.url);
const identifier = /^[A-Za-z_$][A-Za-z\d_$]*$/;
const json = value => JSON.stringify(value);

// Generate only documented JSON Schema constructs; unknown constructs fail visibly.
export function generateTypes(document) {
    const schemas = document?.components?.schemas;
    if (!schemas || typeof schemas !== "object") throw new Error("Missing control API schemas");
    function type(schema) {
        if (schema === true) return "unknown";
        if (schema === false) return "never";
        if (!schema || typeof schema !== "object" || Array.isArray(schema)) throw new Error("Invalid JSON Schema");
        if (Object.keys(schema).length === 0) return "unknown";
        if (schema.$ref) {
            const prefix = "#/components/schemas/", name = schema.$ref.slice(prefix.length);
            if (!schema.$ref.startsWith(prefix) || !Object.hasOwn(schemas, name) || !identifier.test(name)) throw new Error(`Unknown reference ${schema.$ref}`);
            return name;
        }
        if (schema.enum) return schema.enum.map(json).join(" | ") || "never";
        if (schema.anyOf) return schema.anyOf.map(type).join(" | ");
        if (Array.isArray(schema.type)) return schema.type.map(value => type({ ...schema, type: value })).join(" | ");
        switch (schema.type) {
            case "string": return "string";
            case "number": case "integer": return "number";
            case "boolean": return "boolean";
            case "null": return "null";
            case "array": return `Array<${type(schema.items)}>`;
            case "object": {
                const properties = Object.entries(schema.properties ?? {}).sort(([a], [b]) => a < b ? -1 : a > b ? 1 : 0);
                if (!properties.length) return schema.additionalProperties && typeof schema.additionalProperties === "object" ? `Record<string, ${type(schema.additionalProperties)}>` : "Record<string, unknown>";
                const required = new Set(schema.required ?? []);
                return `{\n${properties.map(([name, value]) => `    ${json(name)}${required.has(name) ? "" : "?"}: ${type(value).replaceAll("\n", "\n    ")};`).join("\n")}\n}`;
            }
            default: throw new Error(`Unsupported JSON Schema type: ${json(schema)}`);
        }
    }
    const lines = ["// Generated from specs/contracts/control-api.openapi.json. Do not edit by hand.", "// Regenerate: node scripts/control-api.mjs; verify: node scripts/control-api.mjs --check.", ""];
    for (const [name, schema] of Object.entries(schemas).sort(([a], [b]) => a < b ? -1 : a > b ? 1 : 0)) {
        // Input decoding variants belong to OpenAPI, not the public TS response model.
        if (name.endsWith("RequestShape")) continue;
        if (!identifier.test(name)) throw new Error(`Invalid schema name ${name}`);
        if (schema.enum) {
            const values = name[0].toLowerCase() + name.slice(1) + "Values";
            lines.push(`export const ${values} = ${json(schema.enum)} as const;`, `export type ${name} = typeof ${values}[number];`, "");
        } else lines.push(`export type ${name} = ${type(schema)};`, "");
    }
    // Compile current public receipt checks from the same schemas as their wire types.
    const validatedSchemas = ["CaptureStatus", "CampaignRun", "ReproductionResult", "FindingOccurrence", "Operation", "APIError", "AddedRecordingsView", "DeletedRecordingsView", "MessageView", "ImportResult", "ReproductionAcceptedView", "TLSView"].filter(name => schemas[name]);
    const fieldSchemas = [
        ["LLMAnalysis", "llmAnalysisFields"], ["AnomalyConfig", "anomalyConfigFields"],
        ["ConfigResponse", "configResponseFields"], ["CertCacheView", "certCacheFields"],
        ["LLMView", "llmViewFields"], ["GRPCCampaign", "grpcCampaignFields"], ["CrawlJob", "crawlJobFields"],
    ].filter(([name]) => schemas[name]);
    if (validatedSchemas.length || fieldSchemas.length) {
        function check(schema, expression, refs = []) {
            if (schema === false) return "false";
            if (schema === true || Object.keys(schema).length === 0) return "true";
            if (schema.$ref) {
                const name = schema.$ref.replace("#/components/schemas/", "");
                if (!Object.hasOwn(schemas, name) || refs.includes(name)) throw new Error(`Unsupported validator reference ${schema.$ref}`);
                return check(schemas[name], expression, [...refs, name]);
            }
            if (schema.enum) return `(${schema.enum.map(value => `${expression} === ${json(value)}`).join(" || ")})`;
            if (schema.anyOf) return `(${schema.anyOf.map(value => check(value, expression, refs)).join(" || ")})`;
            if (Array.isArray(schema.type)) return `(${schema.type.map(type => check({ ...schema, type }, expression, refs)).join(" || ")})`;
            switch (schema.type) {
                case "null": return `${expression} === null`;
                case "boolean": return `typeof ${expression} === "boolean"`;
                case "integer": return `Number.isSafeInteger(${expression})`;
                case "number": return `typeof ${expression} === "number" && Number.isFinite(${expression})`;
                case "string": {
                    const tests = [`typeof ${expression} === "string"`];
                    if (schema.format === "date-time") tests.push(`Number.isFinite(Date.parse(${expression}))`);
                    if (schema.pattern) tests.push(`new RegExp(${json(schema.pattern)}).test(${expression})`);
                    return `(${tests.join(" && ")})`;
                }
                case "array": {
                    const item = check(schema.items, "item", refs);
                    return item === "true" ? `Array.isArray(${expression})` : `(Array.isArray(${expression}) && ${expression}.every(item => ${item}))`;
                }
                case "object": {
                    const required = new Set(schema.required ?? []);
                    const tests = [`isControlWireObject(${expression})`];
                    for (const [name, value] of Object.entries(schema.properties ?? {}).sort(([a], [b]) => a < b ? -1 : a > b ? 1 : 0)) {
                        const property = `${expression}[${json(name)}]`, test = check(value, property, refs);
                        tests.push(required.has(name) ? test : `(${property} === undefined || ${test})`);
                    }
                    if (schema.additionalProperties && typeof schema.additionalProperties === "object") {
                        const item = check(schema.additionalProperties, "item", refs);
                        if (item !== "true") tests.push(`Object.values(${expression}).every(item => ${item})`);
                    }
                    return `(${tests.join(" && ")})`;
                }
                default: throw new Error(`Unsupported validator schema ${json(schema)}`);
            }
        }
        lines.push(
            "// Generated structural validation stays aligned with the public wire schemas.",
            "function isControlWireObject(value: unknown): value is Record<string, unknown> {",
            '    return value !== null && typeof value === "object" && !Array.isArray(value);',
            "}",
        );
        for (const name of validatedSchemas) lines.push(
            `export function is${name}(value: unknown): value is ${name} {`,
            `    return ${check(schemas[name], "value")};`,
            "}", "",
        );
        // Per-field guards let UI projections override explicit legacy differences.
        for (const [name, exportName] of fieldSchemas) {
            const required = new Set(schemas[name].required ?? []);
            lines.push(`export const ${exportName} = {`);
            for (const [field, schema] of Object.entries(schemas[name].properties ?? {}).sort(([a], [b]) => a < b ? -1 : a > b ? 1 : 0)) {
                const test = check(schema, "value");
                lines.push(`    ${json(field)}: (value: unknown): value is ${name}[${json(field)}] => ${required.has(field) ? test : `(value === undefined || ${test})`},`);
            }
            lines.push("};", "");
        }
    }
    return lines.join("\n");
}

// --check never rewrites files, so CI catches changes awaiting explicit regeneration.
if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) {
    const expected = generateTypes(JSON.parse(readFileSync(source, "utf8")));
    if (process.argv.includes("--check")) {
        let actual = "";
        try { actual = readFileSync(destination, "utf8"); } catch { /* Missing output is stale. */ }
        if (actual !== expected) {
            console.error("Control API types are stale. Run node scripts/control-api.mjs from web/.");
            process.exitCode = 1;
        }
    } else writeFileSync(destination, expected);
}
