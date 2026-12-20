package llm

import "testing"

func TestImageSupport(t *testing.T) {
	for _, c := range []struct {
		kind, model string
		want        bool
	}{
		{"anthropic", "claude-opus-5-5", true},
		{"claude-cli", "claude-sonnet-5-5", true},
		{"codex-cli", "gpt-6.1-sol", true},
		{"openai", "gpt-5", true},
		{"openai", "llava:13b", true},
		{"openai", "some-unknown-model", true}, // unknown names are assumed to take images
		{"openai", "deepseek-chat", false},
		{"openai", "deepseek-reasoner", false},
		{"openai", "deepseek/deepseek-chat", false},
		{"openai", "DeepSeek-V4", false},
		{"openai", "gpt-3.5-turbo", false},
		{"openai", "gpt-oss-120b", false},
		{"openai", "qwen3-coder:30b", false},
		{"openai", "o3-mini", false},
		{"fake", "deepseek-chat", true}, // the name rule is for OpenAI-compatible endpoints only
	} {
		got, why := ImageSupport(c.kind, c.model)
		if got != c.want || got == (why != "") {
			t.Errorf("ImageSupport(%q, %q) = %v, %q; want %v", c.kind, c.model, got, why, c.want)
		}
	}
}
