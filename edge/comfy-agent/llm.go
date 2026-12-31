package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
)

// Message is one entry of an OpenAI-style chat history.
type Message struct {
	Role       string     `json:"role"`
	Content    string     `json:"content"`
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
}

type ToolCall struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

// LLM talks to an OpenAI-compatible chat endpoint (llama-server). The model
// only ever returns text and tool requests; this program decides what runs.
type LLM struct {
	base string
	hc   *http.Client
}

func (l *LLM) Chat(ctx context.Context, messages []Message, tools []map[string]any) (Message, error) {
	in := map[string]any{
		"messages":    messages,
		"temperature": 0.3,
		"max_tokens":  6000,
	}
	if len(tools) > 0 {
		in["tools"] = tools
	}
	body, err := json.Marshal(in)
	if err != nil {
		return Message{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, l.base+"/v1/chat/completions", bytes.NewReader(body))
	if err != nil {
		return Message{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := l.hc.Do(req)
	if err != nil {
		return Message{}, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return Message{}, err
	}
	if resp.StatusCode != http.StatusOK {
		return Message{}, fmt.Errorf("model server answered %s: %s", resp.Status, truncate(string(raw), 300))
	}
	var out struct {
		Choices []struct {
			Message struct {
				Content   *string    `json:"content"`
				ToolCalls []ToolCall `json:"tool_calls"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return Message{}, fmt.Errorf("model server reply: %w", err)
	}
	if len(out.Choices) == 0 {
		return Message{}, errors.New("model server returned no reply")
	}
	m := Message{Role: "assistant", ToolCalls: out.Choices[0].Message.ToolCalls}
	if c := out.Choices[0].Message.Content; c != nil {
		m.Content = *c
	}
	return m, nil
}
