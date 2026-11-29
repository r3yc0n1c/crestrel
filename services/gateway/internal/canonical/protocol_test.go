package canonical

import "testing"

func TestParseAndTranslateAnthropicToOpenAI(t *testing.T) {
	payload := []byte(`{
		"model": "llama-3.2-3b",
		"system": "Be concise",
		"max_tokens": 256,
		"messages": [
			{"role": "user", "content": [{"type": "text", "text": "Check user 42"}]},
			{"role": "assistant", "content": [{"type": "tool_use", "id": "tu_1", "name": "get_user", "input": {"id": 42}}]},
			{"role": "user", "content": [{"type": "tool_result", "tool_use_id": "tu_1", "content": "ok"}]}
		]
	}`)

	req, err := ParseAnthropicRequest(payload)
	if err != nil {
		t.Fatalf("ParseAnthropicRequest error: %v", err)
	}
	if len(req.Messages) != 4 {
		t.Fatalf("expected 4 normalized messages, got %d", len(req.Messages))
	}
	if req.Messages[0].Role != "system" || req.Messages[2].ToolCalls[0].Name != "get_user" || req.Messages[3].Role != "tool" {
		t.Fatalf("unexpected normalized messages: %+v", req.Messages)
	}

	oaBytes, err := req.ToOpenAIRequest()
	if err != nil {
		t.Fatalf("ToOpenAIRequest error: %v", err)
	}
	roundTrip, err := ParseOpenAIRequest(oaBytes)
	if err != nil {
		t.Fatalf("roundTrip parse error: %v", err)
	}
	if roundTrip.PromptHash() != req.PromptHash() {
		t.Fatalf("prompt hash mismatch across protocol normalization")
	}
}

func TestHashToolCallOrderIndependent(t *testing.T) {
	h1 := HashToolCall("exec_sql", `{"b":2,"a":{"y":1,"x":0}}`)
	h2 := HashToolCall("exec_sql", `{"a":{"x":0,"y":1},"b":2}`)
	if h1 != h2 {
		t.Fatalf("expected canonical tool hash equality, got %s vs %s", h1, h2)
	}

	r1 := Request{Model: "m", Messages: []Message{{Role: "user", Content: "hi"}}}
	r2 := Request{Model: "m", Messages: []Message{{Role: "user", Content: "hi"}}, ResponseSchema: []byte(`{"type":"object"}`)}
	if r1.PromptHash() == r2.PromptHash() {
		t.Fatalf("expected PromptHash to differ when ResponseSchema differs")
	}

	oaWithSchema, err := r2.ToOpenAIRequest()
	if err != nil {
		t.Fatalf("ToOpenAIRequest with schema: %v", err)
	}
	rtSchema, err := ParseOpenAIRequest(oaWithSchema)
	if err != nil || len(rtSchema.ResponseSchema) == 0 {
		t.Fatalf("expected response_format schema to survive ToOpenAIRequest roundtrip, got %q err=%v", string(rtSchema.ResponseSchema), err)
	}
}
