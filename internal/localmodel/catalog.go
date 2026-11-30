// Package localmodel owns the optional local inference process and verified assets.
// Construction and status reads never download, launch or generate anything.
package localmodel

import "runtime"

const ModelID = "qwen3.5-9b-q5_k_m"
const EmbeddingModelID = "qwen3-embedding-0.6b-q8_0"
const EmbeddingDimension = 1024
const RuntimeVersion = "b11669"

type Artifact struct {
	URL    string `json:"-"`
	SHA256 string `json:"sha256"`
	Bytes  int64  `json:"bytes"`
}

type Model struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Filename string `json:"filename"`
	Artifact
}

// These are exact reviewed artifacts, not mutable latest URLs or user URLs.
func Catalog() []Model {
	return []Model{{ID: ModelID, Name: "Qwen3.5-9B · Q5_K_M", Filename: "Qwen3.5-9B-Q5_K_M.gguf", Artifact: Artifact{
		URL:    "https://huggingface.co/unsloth/Qwen3.5-9B-GGUF/resolve/3885219b6810b007914f3a7950a8d1b469d598a5/Qwen3.5-9B-Q5_K_M.gguf",
		SHA256: "dc2a39aef291f91a9116ad214058da0d86eb648743a124bd8c333787c4b9c91c", Bytes: 6577841376,
	}}}
}

func EmbeddingModel() Model {
	return Model{ID: EmbeddingModelID, Name: "Qwen3-Embedding-0.6B · Q8_0", Filename: "Qwen3-Embedding-0.6B-Q8_0.gguf", Artifact: Artifact{
		URL:    "https://huggingface.co/Qwen/Qwen3-Embedding-0.6B-GGUF/resolve/370f27d/Qwen3-Embedding-0.6B-Q8_0.gguf",
		SHA256: "06507c7b42688469c4e7298b0a1e16deff06caf291cf0a5b278c308249c3e439", Bytes: 639150592,
	}}
}

func runtimeArtifact() (Artifact, bool) {
	if runtime.GOOS != "darwin" || runtime.GOARCH != "arm64" {
		return Artifact{}, false
	}
	return Artifact{URL: "https://github.com/ggml-org/llama.cpp/releases/download/b11669/llama-b11669-bin-macos-arm64.tar.gz", SHA256: "dbed55493d72bc1ba2babc8770d669c2289b5bc4ee9fb2a4dfc158d45b7d13fd", Bytes: 12191582}, true
}
