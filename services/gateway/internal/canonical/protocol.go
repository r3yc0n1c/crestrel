package canonical

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
)

type Protocol string

const (
	ProtocolOpenAI    Protocol = "openai"
	ProtocolAnthropic Protocol = "anthropic"
)

type ToolCall struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type Message struct {
	Role       string     `json:"role"`
	Content    string     `json:"content"`
	Name       string     `json:"name,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`
}

type ToolDef struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters,omitempty"`
}

type Request struct {
	Protocol       Protocol        `json:"protocol"`
	Model          string          `json:"model"`
	Messages       []Message       `json:"messages"`
	Tools          []ToolDef       `json:"tools,omitempty"`
	Temperature    *float64        `json:"temperature,omitempty"`
	MaxTokens      int             `json:"max_tokens,omitempty"`
	Seed           *int64          `json:"seed,omitempty"`
	Stream         bool            `json:"stream,omitempty"`
	ResponseSchema json.RawMessage `json:"response_schema,omitempty"`
	RawBody        json.RawMessage `json:"-"`
}

type Response struct {
	ID         string     `json:"id"`
	Model      string     `json:"model"`
	Content    string     `json:"content"`
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`
	StopReason string     `json:"stop_reason"`
	TokensIn   int        `json:"tokens_in"`
	TokensOut  int        `json:"tokens_out"`
}

// ParseOpenAIRequest normalizes an OpenAI /v1/chat/completions JSON body.
func ParseOpenAIRequest(raw []byte) (Request, error) {
	var in struct {
		Model    string `json:"model"`
		Messages []struct {
			Role       string          `json:"role"`
			Content    json.RawMessage `json:"content"`
			Name       string          `json:"name,omitempty"`
			ToolCallID string          `json:"tool_call_id,omitempty"`
			ToolCalls  []struct {
				ID       string `json:"id"`
				Type     string `json:"type"`
				Function struct {
					Name      string `json:"name"`
					Arguments string `json:"arguments"`
				} `json:"function"`
			} `json:"tool_calls,omitempty"`
		} `json:"messages"`
		Tools []struct {
			Type     string `json:"type"`
			Function struct {
				Name        string          `json:"name"`
				Description string          `json:"description"`
				Parameters  json.RawMessage `json:"parameters"`
			} `json:"function"`
		} `json:"tools,omitempty"`
		Temperature    *float64 `json:"temperature"`
		MaxTokens      int      `json:"max_tokens"`
		Seed           *int64   `json:"seed"`
		Stream         bool     `json:"stream"`
		ResponseFormat *struct {
			Type       string `json:"type"`
			JSONSchema *struct {
				Schema json.RawMessage `json:"schema"`
			} `json:"json_schema"`
		} `json:"response_format"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return Request{}, fmt.Errorf("invalid openai payload: %w", err)
	}
	if in.Model == "" {
		return Request{}, fmt.Errorf("model is required")
	}

	req := Request{
		Protocol:    ProtocolOpenAI,
		Model:       in.Model,
		Temperature: in.Temperature,
		MaxTokens:   in.MaxTokens,
		Seed:        in.Seed,
		Stream:      in.Stream,
		RawBody:     raw,
	}
	if in.ResponseFormat != nil && in.ResponseFormat.JSONSchema != nil {
		req.ResponseSchema = in.ResponseFormat.JSONSchema.Schema
	}

	for _, m := range in.Messages {
		msg := Message{
			Role:       m.Role,
			Content:    extractTextContent(m.Content),
			Name:       m.Name,
			ToolCallID: m.ToolCallID,
		}
		for _, tc := range m.ToolCalls {
			msg.ToolCalls = append(msg.ToolCalls, ToolCall{
				ID:        tc.ID,
				Name:      tc.Function.Name,
				Arguments: tc.Function.Arguments,
			})
		}
		req.Messages = append(req.Messages, msg)
	}

	for _, t := range in.Tools {
		req.Tools = append(req.Tools, ToolDef{
			Name:        t.Function.Name,
			Description: t.Function.Description,
			Parameters:  t.Function.Parameters,
		})
	}
	return req, nil
}

// ParseAnthropicRequest normalizes an Anthropic /v1/messages JSON body.
func ParseAnthropicRequest(raw []byte) (Request, error) {
	var in struct {
		Model       string          `json:"model"`
		System      json.RawMessage `json:"system"`
		MaxTokens   int             `json:"max_tokens"`
		Temperature *float64        `json:"temperature"`
		Stream      bool            `json:"stream"`
		Messages    []struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
		Tools []struct {
			Name        string          `json:"name"`
			Description string          `json:"description"`
			InputSchema json.RawMessage `json:"input_schema"`
		} `json:"tools,omitempty"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return Request{}, fmt.Errorf("invalid anthropic payload: %w", err)
	}
	if in.Model == "" {
		return Request{}, fmt.Errorf("model is required")
	}

	req := Request{
		Protocol:    ProtocolAnthropic,
		Model:       in.Model,
		MaxTokens:   in.MaxTokens,
		Temperature: in.Temperature,
		Stream:      in.Stream,
		RawBody:     raw,
	}
	if sys := extractTextContent(in.System); sys != "" {
		req.Messages = append(req.Messages, Message{Role: "system", Content: sys})
	}

	for _, m := range in.Messages {
		msg := extractAnthropicMessage(m.Role, m.Content)
		req.Messages = append(req.Messages, msg...)
	}
	for _, t := range in.Tools {
		req.Tools = append(req.Tools, ToolDef{
			Name:        t.Name,
			Description: t.Description,
			Parameters:  t.InputSchema,
		})
	}
	return req, nil
}

func extractAnthropicMessage(role string, raw json.RawMessage) []Message {
	if len(raw) == 0 {
		return nil
	}
	var asStr string
	if json.Unmarshal(raw, &asStr) == nil {
		return []Message{{Role: role, Content: asStr}}
	}

	var blocks []struct {
		Type      string          `json:"type"`
		Text      string          `json:"text"`
		ID        string          `json:"id"`
		Name      string          `json:"name"`
		Input     json.RawMessage `json:"input"`
		ToolUseID string          `json:"tool_use_id"`
		Content   json.RawMessage `json:"content"`
	}
	if err := json.Unmarshal(raw, &blocks); err != nil {
		return []Message{{Role: role, Content: string(raw)}}
	}

	var out []Message
	var mainMsg Message
	mainMsg.Role = role
	var texts []string

	for _, b := range blocks {
		switch b.Type {
		case "text":
			texts = append(texts, b.Text)
		case "tool_use":
			mainMsg.ToolCalls = append(mainMsg.ToolCalls, ToolCall{
				ID:        b.ID,
				Name:      b.Name,
				Arguments: string(b.Input),
			})
		case "tool_result":
			out = append(out, Message{
				Role:       "tool",
				ToolCallID: b.ToolUseID,
				Content:    extractTextContent(b.Content),
			})
		}
	}
	mainMsg.Content = strings.Join(texts, "\n")
	if mainMsg.Content != "" || len(mainMsg.ToolCalls) > 0 {
		out = append([]Message{mainMsg}, out...)
	}
	return out
}

func extractTextContent(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &parts) == nil {
		var sb strings.Builder
		for i, p := range parts {
			if p.Text != "" {
				if i > 0 && sb.Len() > 0 {
					sb.WriteByte('\n')
				}
				sb.WriteString(p.Text)
			}
		}
		return sb.String()
	}
	return strings.TrimSpace(string(raw))
}

// ToOpenAIRequest converts a canonical Request into an OpenAI /v1/chat/completions payload for upstream forwarding.
func (r Request) ToOpenAIRequest() ([]byte, error) {
	type oaToolCall struct {
		ID       string `json:"id"`
		Type     string `json:"type"`
		Function struct {
			Name      string `json:"name"`
			Arguments string `json:"arguments"`
		} `json:"function"`
	}
	type oaMsg struct {
		Role       string       `json:"role"`
		Content    string       `json:"content"`
		Name       string       `json:"name,omitempty"`
		ToolCallID string       `json:"tool_call_id,omitempty"`
		ToolCalls  []oaToolCall `json:"tool_calls,omitempty"`
	}
	type oaTool struct {
		Type     string `json:"type"`
		Function struct {
			Name        string          `json:"name"`
			Description string          `json:"description,omitempty"`
			Parameters  json.RawMessage `json:"parameters,omitempty"`
		} `json:"function"`
	}
	type oaRespSchema struct {
		Schema json.RawMessage `json:"schema"`
	}
	type oaRespFmt struct {
		Type       string        `json:"type"`
		JSONSchema *oaRespSchema `json:"json_schema,omitempty"`
	}
	payload := struct {
		Model          string     `json:"model"`
		Messages       []oaMsg    `json:"messages"`
		Tools          []oaTool   `json:"tools,omitempty"`
		Temperature    *float64   `json:"temperature,omitempty"`
		MaxTokens      int        `json:"max_tokens,omitempty"`
		Seed           *int64     `json:"seed,omitempty"`
		Stream         bool       `json:"stream,omitempty"`
		ResponseFormat *oaRespFmt `json:"response_format,omitempty"`
	}{
		Model:       r.Model,
		Temperature: r.Temperature,
		MaxTokens:   r.MaxTokens,
		Seed:        r.Seed,
		Stream:      r.Stream,
	}
	if len(r.ResponseSchema) > 0 {
		payload.ResponseFormat = &oaRespFmt{
			Type:       "json_schema",
			JSONSchema: &oaRespSchema{Schema: r.ResponseSchema},
		}
	}

	for _, m := range r.Messages {
		om := oaMsg{
			Role:       m.Role,
			Content:    m.Content,
			Name:       m.Name,
			ToolCallID: m.ToolCallID,
		}
		for _, tc := range m.ToolCalls {
			otc := oaToolCall{ID: tc.ID, Type: "function"}
			otc.Function.Name = tc.Name
			otc.Function.Arguments = tc.Arguments
			om.ToolCalls = append(om.ToolCalls, otc)
		}
		payload.Messages = append(payload.Messages, om)
	}
	for _, t := range r.Tools {
		var ot oaTool
		ot.Type = "function"
		ot.Function.Name = t.Name
		ot.Function.Description = t.Description
		ot.Function.Parameters = t.Parameters
		payload.Tools = append(payload.Tools, ot)
	}
	return json.Marshal(payload)
}

// ParseOpenAIResponse parses a standard OpenAI chat completion response.
func ParseOpenAIResponse(raw []byte) (Response, error) {
	var in struct {
		ID      string `json:"id"`
		Model   string `json:"model"`
		Choices []struct {
			FinishReason string `json:"finish_reason"`
			Message      struct {
				Content   string `json:"content"`
				ToolCalls []struct {
					ID       string `json:"id"`
					Type     string `json:"type"`
					Function struct {
						Name      string `json:"name"`
						Arguments string `json:"arguments"`
					} `json:"function"`
				} `json:"tool_calls"`
			} `json:"message"`
		} `json:"choices"`
		Usage struct {
			PromptTokens     int `json:"prompt_tokens"`
			CompletionTokens int `json:"completion_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return Response{}, fmt.Errorf("parse openai response: %w", err)
	}
	resp := Response{
		ID:        in.ID,
		Model:     in.Model,
		TokensIn:  in.Usage.PromptTokens,
		TokensOut: in.Usage.CompletionTokens,
	}
	if len(in.Choices) > 0 {
		ch := in.Choices[0]
		resp.Content = ch.Message.Content
		resp.StopReason = ch.FinishReason
		for _, tc := range ch.Message.ToolCalls {
			resp.ToolCalls = append(resp.ToolCalls, ToolCall{
				ID:        tc.ID,
				Name:      tc.Function.Name,
				Arguments: tc.Function.Arguments,
			})
		}
	}
	return resp, nil
}

// ToOpenAIResponse serializes canonical Response back into OpenAI JSON wire format without map allocations.
func (r Response) ToOpenAIResponse() ([]byte, error) {
	type oaTC struct {
		ID       string `json:"id"`
		Type     string `json:"type"`
		Function struct {
			Name      string `json:"name"`
			Arguments string `json:"arguments"`
		} `json:"function"`
	}
	type oaMsg struct {
		Role      string `json:"role"`
		Content   string `json:"content"`
		ToolCalls []oaTC `json:"tool_calls,omitempty"`
	}
	type oaChoice struct {
		Index        int    `json:"index"`
		FinishReason string `json:"finish_reason"`
		Message      oaMsg  `json:"message"`
	}
	type oaUsage struct {
		PromptTokens     int `json:"prompt_tokens"`
		CompletionTokens int `json:"completion_tokens"`
		TotalTokens      int `json:"total_tokens"`
	}
	type oaResp struct {
		ID      string     `json:"id"`
		Object  string     `json:"object"`
		Model   string     `json:"model"`
		Choices []oaChoice `json:"choices"`
		Usage   oaUsage    `json:"usage"`
	}

	var tcs []oaTC
	if len(r.ToolCalls) > 0 {
		tcs = make([]oaTC, len(r.ToolCalls))
		for i, tc := range r.ToolCalls {
			tcs[i].ID = tc.ID
			tcs[i].Type = "function"
			tcs[i].Function.Name = tc.Name
			tcs[i].Function.Arguments = tc.Arguments
		}
	}
	finish := r.StopReason
	if finish == "" {
		if len(tcs) > 0 {
			finish = "tool_calls"
		} else {
			finish = "stop"
		}
	}
	return json.Marshal(oaResp{
		ID:     r.ID,
		Object: "chat.completion",
		Model:  r.Model,
		Choices: []oaChoice{{
			Index:        0,
			FinishReason: finish,
			Message:      oaMsg{Role: "assistant", Content: r.Content, ToolCalls: tcs},
		}},
		Usage: oaUsage{
			PromptTokens:     r.TokensIn,
			CompletionTokens: r.TokensOut,
			TotalTokens:      r.TokensIn + r.TokensOut,
		},
	})
}

// ToAnthropicResponse serializes canonical Response into Anthropic /v1/messages JSON format.
func (r Response) ToAnthropicResponse() ([]byte, error) {
	var blocks []map[string]any
	if r.Content != "" {
		blocks = append(blocks, map[string]any{
			"type": "text",
			"text": r.Content,
		})
	}
	for _, tc := range r.ToolCalls {
		var inputObj any = map[string]any{}
		if tc.Arguments != "" {
			_ = json.Unmarshal([]byte(tc.Arguments), &inputObj)
		}
		blocks = append(blocks, map[string]any{
			"type":  "tool_use",
			"id":    tc.ID,
			"name":  tc.Name,
			"input": inputObj,
		})
	}
	stop := "end_turn"
	if len(r.ToolCalls) > 0 || r.StopReason == "tool_calls" || r.StopReason == "tool_use" {
		stop = "tool_use"
	}
	out := map[string]any{
		"id":          r.ID,
		"type":        "message",
		"role":        "assistant",
		"model":       r.Model,
		"content":     blocks,
		"stop_reason": stop,
		"usage": map[string]int{
			"input_tokens":  r.TokensIn,
			"output_tokens": r.TokensOut,
		},
	}
	return json.Marshal(out)
}

// PromptText renders normalized messages deterministically for hashing, PII scanning, and embedding.
func (r Request) PromptText() string {
	var sb strings.Builder
	for i, m := range r.Messages {
		if i > 0 {
			sb.WriteByte('\n')
		}
		sb.WriteString(m.Role)
		sb.WriteString(": ")
		sb.WriteString(m.Content)
		for _, tc := range m.ToolCalls {
			sb.WriteString(" [tool:")
			sb.WriteString(tc.Name)
			sb.WriteByte('(')
			sb.WriteString(CanonicalizeJSON(tc.Arguments))
			sb.WriteString(")]")
		}
	}
	return sb.String()
}

// SpecHash computes a deterministic SHA-256 over response JSON schema and declared tool schemas.
func (r Request) SpecHash() string {
	if len(r.ResponseSchema) == 0 && len(r.Tools) == 0 {
		return ""
	}
	h := sha256.New()
	if len(r.ResponseSchema) > 0 {
		h.Write([]byte("schema:"))
		h.Write([]byte(CanonicalizeJSON(string(r.ResponseSchema))))
	}
	for _, t := range r.Tools {
		h.Write([]byte{0})
		h.Write([]byte(t.Name))
		h.Write([]byte{0})
		h.Write([]byte(CanonicalizeJSON(string(t.Parameters))))
	}
	return hex.EncodeToString(h.Sum(nil))
}

// PromptHash computes a deterministic SHA-256 over model, normalized messages, and response/tool schemas.
func (r Request) PromptHash() string {
	h := sha256.New()
	h.Write([]byte(r.Model))
	h.Write([]byte{0})
	h.Write([]byte(r.SpecHash()))
	h.Write([]byte{0})
	h.Write([]byte(r.PromptText()))
	return hex.EncodeToString(h.Sum(nil))
}

func MustJSON(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		return json.RawMessage(`{}`)
	}
	return b
}

func WriteJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func WriteErr(w http.ResponseWriter, status int, msg string) {
	WriteJSON(w, status, map[string]any{"error": msg})
}

// CanonicalizeJSON normalizes JSON keys recursively so argument hashing is order-independent.
func CanonicalizeJSON(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "{}"
	}
	var v any
	if err := json.Unmarshal([]byte(trimmed), &v); err != nil {
		return trimmed
	}
	b, err := marshalSorted(v)
	if err != nil {
		return trimmed
	}
	return string(b)
}

func HashToolCall(toolName, argsJSON string) string {
	h := sha256.New()
	h.Write([]byte(toolName))
	h.Write([]byte{0})
	h.Write([]byte(CanonicalizeJSON(argsJSON)))
	return hex.EncodeToString(h.Sum(nil))
}

func marshalSorted(v any) ([]byte, error) {
	switch val := v.(type) {
	case map[string]any:
		keys := make([]string, 0, len(val))
		for k := range val {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		var sb strings.Builder
		sb.WriteByte('{')
		for i, k := range keys {
			if i > 0 {
				sb.WriteByte(',')
			}
			kb, _ := json.Marshal(k)
			vb, err := marshalSorted(val[k])
			if err != nil {
				return nil, err
			}
			sb.Write(kb)
			sb.WriteByte(':')
			sb.Write(vb)
		}
		sb.WriteByte('}')
		return []byte(sb.String()), nil
	case []any:
		var sb strings.Builder
		sb.WriteByte('[')
		for i, item := range val {
			if i > 0 {
				sb.WriteByte(',')
			}
			ib, err := marshalSorted(item)
			if err != nil {
				return nil, err
			}
			sb.Write(ib)
		}
		sb.WriteByte(']')
		return []byte(sb.String()), nil
	default:
		return json.Marshal(val)
	}
}
