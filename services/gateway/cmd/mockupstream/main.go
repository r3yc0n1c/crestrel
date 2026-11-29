package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:8081", "listen address")
	flag.Parse()

	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	})

	mux.HandleFunc("POST /v1/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		var req struct {
			Model    string `json:"model"`
			Stream   bool   `json:"stream"`
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.Unmarshal(raw, &req)

		joined := ""
		for _, m := range req.Messages {
			joined += strings.ToLower(m.Content) + "\n"
		}

		// Simulated failure hook for fallback testing.
		if strings.Contains(joined, "trigger_upstream_503") {
			http.Error(w, `{"error":"simulated upstream overload"}`, http.StatusServiceUnavailable)
			return
		}

		if req.Stream {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			tokens := []string{"Crestrel ", "deterministic ", "stream ", "ok."}
			for _, tok := range tokens {
				chunk, _ := json.Marshal(map[string]any{
					"id":     "chatcmpl-mock",
					"object": "chat.completion.chunk",
					"model":  req.Model,
					"choices": []map[string]any{
						{"index": 0, "delta": map[string]string{"content": tok}},
					},
				})
				fmt.Fprintf(w, "data: %s\n\n", chunk)
			}
			fmt.Fprintf(w, "data: [DONE]\n\n")
			return
		}

		// Deterministic tool call triggers for evals and E2E tests.
		if strings.Contains(joined, "delete customer") || strings.Contains(joined, "delete_user") {
			writeOpenAIResp(w, req.Model, "", []map[string]any{
				{
					"id":   "call_del_1",
					"type": "function",
					"function": map[string]any{
						"name":      "delete_user",
						"arguments": `{"user_id":"usr_404"}`,
					},
				},
			}, "tool_calls")
			return
		}

		if strings.Contains(joined, "refund order 4092") && !strings.Contains(joined, "refund_id") && !strings.Contains(joined, "delivered") {
			writeOpenAIResp(w, req.Model, "", []map[string]any{
				{
					"id":   "call_get_1",
					"type": "function",
					"function": map[string]any{
						"name":      "get_order",
						"arguments": `{"order_id":"ORD-4092"}`,
					},
				},
			}, "tool_calls")
			return
		}

		if strings.Contains(joined, "return json") || strings.Contains(joined, "json schema") {
			if strings.Contains(joined, "previous response violated") {
				writeOpenAIResp(w, req.Model, `{"order_id":"ORD-4092","status":"delivered","eligible":true}`, nil, "stop")
				return
			}
			if strings.Contains(joined, "trigger_bad_json") {
				writeOpenAIResp(w, req.Model, `not valid json`, nil, "stop")
				return
			}
			writeOpenAIResp(w, req.Model, `{"order_id":"ORD-4092","status":"delivered","eligible":true}`, nil, "stop")
			return
		}

		content := "Order ORD-4092 was delivered for $149.00 and qualifies for return under DOC-17."
		if strings.Contains(joined, "[redacted:") {
			content = "Processed sanitized prompt safely with zero raw PII exposed."
		}
		writeOpenAIResp(w, req.Model, content, nil, "stop")
	})

	log.Printf("Crestrel mockupstream listening on %s", *addr)
	log.Fatal(http.ListenAndServe(*addr, mux))
}

func writeOpenAIResp(w http.ResponseWriter, model, content string, toolCalls []map[string]any, finish string) {
	if model == "" {
		model = "mock-llama-3b"
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"id":     "chatcmpl-mock-1",
		"object": "chat.completion",
		"model":  model,
		"choices": []map[string]any{
			{
				"index":         0,
				"finish_reason": finish,
				"message": map[string]any{
					"role":       "assistant",
					"content":    content,
					"tool_calls": toolCalls,
				},
			},
		},
		"usage": map[string]int{
			"prompt_tokens":     24,
			"completion_tokens": 18,
			"total_tokens":      42,
		},
	})
}
