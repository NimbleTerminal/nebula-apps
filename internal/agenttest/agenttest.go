// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

// Package agenttest is a model server for tests. It speaks the OpenAI chat
// API and gives replies that the test wrote.
package agenttest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

// Reply is the model's answer to one request: text, or a call to a tool.
type Reply struct {
	Text string
	Tool string         // the tool's name, if the reply is a call
	Args map[string]any // the call's arguments
}

// Server starts a model server and returns its base URL. Each answer takes
// delay. The server repeats the last reply once it has given them all.
func Server(t *testing.T, delay time.Duration, replies ...Reply) string {
	t.Helper()
	var (
		mu   sync.Mutex
		next int
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		n := next
		next++
		mu.Unlock()
		select {
		case <-time.After(delay):
		case <-r.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		delta, finish := replies[min(n, len(replies)-1)].delta(n)
		for _, choice := range []map[string]any{
			{"index": 0, "delta": delta, "finish_reason": nil},
			{"index": 0, "delta": map[string]any{}, "finish_reason": finish},
		} {
			chunk, err := json.Marshal(map[string]any{
				"id": "chat-1", "object": "chat.completion.chunk", "created": 1, "model": "test",
				"choices": []any{choice},
			})
			if err != nil {
				t.Errorf("reply %d: %v", n, err)
				return
			}
			fmt.Fprintf(w, "data: %s\n\n", chunk)
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	t.Cleanup(srv.Close)
	return srv.URL + "/v1"
}

func (r Reply) delta(n int) (delta map[string]any, finish string) {
	if r.Tool == "" {
		return map[string]any{"role": "assistant", "content": r.Text}, "stop"
	}
	args, _ := json.Marshal(r.Args)
	return map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{
		"index": 0, "id": fmt.Sprintf("call-%d", n), "type": "function",
		"function": map[string]any{"name": r.Tool, "arguments": string(args)},
	}}}, "tool_calls"
}
