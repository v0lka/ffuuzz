import { describe, expect, it } from "vitest";
import { localLLMPatchErrors, localLLMSettingErrors, localServerDefaults } from "../localLLM";
import { configFixture } from "@/test/config-fixtures";

describe("local server drafts", () => {
    it.each(["", "http://localhost:1234/v1", "http://127.0.0.1:1234/v1", "https://127.2.3.4/v1", "http://[::1]:1234/v1", "https://api.openai.com/v1", "http://192.168.1.1:1234/v1", "http://localhost.example.test/v1", "http://127.0.0.1.example.test/v1", "http://[::2]:1234/v1"])("accepts configured endpoint %s without contacting it", base_url => {
        expect(localLLMSettingErrors({ ...configFixture.llm, enabled: true, base_url, api_key: "" })).toEqual({});
    });
    it.each(["http://user:secret@localhost:1234/v1", "http://localhost:1234/v1?token=secret", "http://localhost:1234/v1#fragment", "file:///tmp/model", "not-a-url"])("blocks invalid saved endpoint %s even when disabled", base_url => {
        const draft = { ...configFixture.llm, enabled: false, base_url };
        expect(localLLMSettingErrors(draft)).toHaveProperty("llm.base_url"); expect(draft.base_url).toBe(base_url);
    });
    it.each(["ollama", "anthropic", "", "unknown"])("rejects the unsupported saved provider %j without rewriting it", provider => {
        const draft = { ...configFixture.llm, provider };
        expect(localLLMSettingErrors(draft)).toHaveProperty("llm.provider"); expect(draft.provider).toBe(provider);
    });
    it("keeps recommended defaults explicit and accepts a user-chosen local model", () => {
        expect(localServerDefaults).toEqual({ provider: "openai", base_url: "http://127.0.0.1:1234/v1", model: "openai/gpt-oss-20b", response_format: "text" });
        expect(localLLMSettingErrors({ ...configFixture.llm, enabled: true, model: "my-finetune:v7" })).toEqual({});
    });
    it.each(["http://localhost:1234/v1?", "http://localhost:1234/v1#", "http://@localhost:1234/v1", " http://localhost:1234/v1"])("rejects URL details that the server refuses: %s", base_url => {
        expect(localLLMSettingErrors({ ...configFixture.llm, base_url })).toHaveProperty("llm.base_url");
    });
    it("rejects control characters in a loaded model identifier", () => {
        expect(localLLMSettingErrors({ ...configFixture.llm, model: "local/invalid\u0000model" })).toHaveProperty("llm.model");
    });
    it("checks output and loaded context together, resolving only the explicit zero output default", () => {
        expect(localLLMSettingErrors({ ...configFixture.llm, max_tokens: 0, context_tokens: 4096 })).toHaveProperty("llm.context_tokens");
        expect(localLLMSettingErrors({ ...configFixture.llm, max_tokens: 0, context_tokens: 4097 })).toEqual({});
        expect(localLLMSettingErrors({ ...configFixture.llm, context_tokens: 2000000 })).toEqual({});
        expect(localLLMSettingErrors({ ...configFixture.llm, max_tokens: 32769, context_tokens: 65536 })).toHaveProperty("llm.max_tokens");
    });
    it("rechecks related token limits on edits and activation without rewriting untouched saved values", () => {
        const invalid = { ...configFixture.llm, context_tokens: 1024 };
        expect(localLLMPatchErrors(invalid, { ...invalid, model: "another-local-model" })).toEqual({});
        expect(localLLMPatchErrors(invalid, { ...invalid, enabled: true })).toHaveProperty("llm.context_tokens");
        expect(localLLMPatchErrors(configFixture.llm, { ...configFixture.llm, max_tokens: 8192 })).toHaveProperty("llm.context_tokens");
        expect(invalid.context_tokens).toBe(1024);
    });
    it.each(["", "estimate", "llama_cpp"])("accepts the explicit context-check mode %j without contacting a model", context_preflight => {
        expect(localLLMSettingErrors({ ...configFixture.llm, context_preflight })).toEqual({});
    });
    it.each(["LLAMA_CPP", " llama_cpp", "llama.cpp", "unknown"])("rejects unsupported context checking %j without rewriting the draft", context_preflight => {
        const draft = { ...configFixture.llm, context_preflight };
        expect(localLLMSettingErrors(draft)).toHaveProperty("llm.context_preflight");
        expect(draft.context_preflight).toBe(context_preflight);
    });
});
