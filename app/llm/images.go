package llm

import "strings"

// A provider does not say which of its models take images. The first image
// sent to a model that cannot take one is refused, in words that differ per
// provider; ImageRefused recognises those words. It reads the error's text,
// since every adapter (HTTP or CLI) puts the provider's own message in its
// error.
//
// The wordings, and where they come from:
//   - OpenAI chat completions, 400: "Invalid content type. image_url is only
//     supported by certain models." (seen in user reports, e.g. gpt-3.5-turbo)
//   - DeepSeek, and gateways in front of it, 400: "Failed to deserialize the
//     JSON body into the target type: messages[2]: unknown variant `image_url`,
//     expected `text` at line 1 column 747937" (seen in user reports)
//   - OpenRouter, 404: "No endpoints found that support image input" (seen in
//     user reports, also for text-only models behind OpenRouter)
//   - vLLM: "... is not a multimodal model", and "At most 0 image(s) may be
//     provided in one request"; llama.cpp: "image input is not supported";
//     LM Studio: "Model does not support images". These come from the servers'
//     documentation and third-party reports, not from a response we saw.
//   - Anthropic's API: every Claude model takes images, so no refusal of this
//     kind is documented; an Anthropic-compatible endpoint in front of another
//     model answers in its own words, which the generic phrases below catch.
//   - Claude Code and Codex print the provider's message after their own
//     prefix ("Claude Code: ...", "Codex: ..."); no refusal text from either
//     was observed, so only the generic phrases can match them.
var imageRefusals = []string{
	"image_url is only supported by certain models",
	"unknown variant `image_url`",
	"no endpoints found that support image input",
	"not a multimodal model",
	"at most 0 image",
	"image input is not supported",
	"does not support image", // "...support images", "...support image input(s)"
	"doesn't support image",
	"do not support image",
	"does not support vision",
	"doesn't support vision",
	"image inputs are not supported",
	"images are not supported",
	"image content is not supported",
	"vision is not supported",
	"vision input is not supported",
}

// notAboutTheModel are image errors that say the picture is the problem (too
// large, damaged), not the model: never learned from.
var notAboutTheModel = []string{
	"could not process image", "image exceeds", "too large", "too big", "invalid base64", "invalid image", "corrupt", "decode",
}

// ImageRefused reports whether err says the model cannot take images.
func ImageRefused(err error) bool {
	if err == nil {
		return false
	}
	s := strings.ToLower(err.Error())
	for _, bad := range notAboutTheModel {
		if strings.Contains(s, bad) {
			return false
		}
	}
	for _, hint := range imageRefusals {
		if strings.Contains(s, hint) {
			return true
		}
	}
	return false
}
