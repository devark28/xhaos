package llm

import (
	"errors"
	"testing"
)

func TestImageRefused(t *testing.T) {
	yes := []string{
		`400 Bad Request: {"error":{"message":"Invalid content type. image_url is only supported by certain models.","type":"invalid_request_error","param":"messages.[1].content.[0].type","code":null}}`,
		"400 Bad Request: Failed to deserialize the JSON body into the target type: messages[2]: unknown variant `image_url`, expected `text` at line 1 column 747937",
		"404 Not Found: No endpoints found that support image input",
		"400: Qwen/Qwen3-8B is not a multimodal model",
		"At most 0 image(s) may be provided in one request.",
		"image input is not supported - hint: provide the model with an mmproj",
		"Model does not support images",
		"Claude Code: this model does not support image inputs",
	}
	for _, s := range yes {
		if !ImageRefused(errors.New(s)) {
			t.Errorf("not recognised as an image refusal: %s", s)
		}
	}
	no := []string{
		"401 Unauthorized: invalid x-api-key",
		"400: prompt is too long: 250000 tokens > 200000 maximum",
		"400: Could not process image",
		"400: image exceeds 5 MB maximum: 7340032 bytes > 5242880 bytes",
		"400: invalid base64 data in image",
		"429 rate limit: images per minute",
		"connection reset by peer",
		"400: messages.1.content: tools are not supported by this model",
	}
	for _, s := range no {
		if ImageRefused(errors.New(s)) {
			t.Errorf("wrongly taken for an image refusal: %s", s)
		}
	}
	if ImageRefused(nil) {
		t.Error("nil is no refusal")
	}
}
