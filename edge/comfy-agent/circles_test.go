package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestSearchByOutputType(t *testing.T) {
	tools := &Tools{comfy: &Comfy{nodes: map[string]*NodeDef{
		"SAM3_Detect":            {Name: "SAM3_Detect", Inputs: []InputSpec{{Name: "model", Type: "MODEL", Required: true}}, Outputs: []string{"MASK"}},
		"AddLora":                {Name: "AddLora", Inputs: []InputSpec{{Name: "model", Type: "MODEL", Required: true}}, Outputs: []string{"MODEL"}},
		"CheckpointLoaderSimple": {Name: "CheckpointLoaderSimple", Outputs: []string{"MODEL", "CLIP", "VAE"}},
		"Paid":                   {Name: "Paid", APINode: true, Outputs: []string{"MODEL"}},
	}}}
	out := tools.searchNodes("", "model")
	if !strings.HasPrefix(out, "CheckpointLoaderSimple") || !strings.Contains(out, "AddLora") || strings.Contains(out, "SAM3") || strings.Contains(out, "Paid") {
		t.Errorf("want the source first, then the pass-through, and nothing else:\n%s", out)
	}
	if out := tools.searchNodes("lora", "MODEL"); !strings.HasPrefix(out, "AddLora") || strings.Contains(out, "Checkpoint") {
		t.Errorf("words and type should combine:\n%s", out)
	}
	if out := tools.searchNodes("", "NOPE"); !strings.Contains(out, "produces NOPE") {
		t.Errorf("got %s", out)
	}
}

func TestCircles(t *testing.T) {
	c := newCircles()
	c.note("search_nodes", "A — a\nB — b", false)
	for i := 1; i < stopAfter; i++ {
		hint := c.note("search_nodes", "B — b\n(2 matches)", false)
		if (hint != "") != (i == nudgeAfter) || c.stuck() {
			t.Fatalf("after %d: hint %q, stuck %v", i, hint, c.stuck())
		}
	}
	if c.note("node_info", "A — a, inputs …", false); c.row != 0 {
		t.Error("something new should end the row")
	}
	for i := 0; i < stopAfter; i++ {
		c.note("search_nodes", "No installed node type", false)
	}
	if !c.stuck() {
		t.Error("should be stuck")
	}
}

// A model that only ever searches must still end in an answer.
func TestStuckModelIsMadeToAnswer(t *testing.T) {
	comfy, _ := memoryFakes(t)
	for name, limit := range map[string]int{"circles": 30, "step limit": 2} {
		calls := 0
		var last string
		model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			last = string(b)
			calls++
			if strings.Contains(last, `"tools":[`) {
				fmt.Fprintf(w, `{"choices":[{"message":{"content":"","tool_calls":[{"id":"c%d","type":"function","function":{"name":"search_nodes","arguments":"{\"query\":\"loader %d\"}"}}]}}]}`, calls, calls)
				return
			}
			fmt.Fprint(w, `{"choices":[{"message":{"content":"Here is what I know.\n<tool_call>x</tool_call>"}}]}`)
		}))
		var answers []string
		s := &session{llm: &LLM{base: model.URL, hc: newHTTPClient(5 * time.Second)}, tools: &Tools{comfy: comfy}, maxSteps: limit,
			show: func(kind, text string) {
				if kind == "answer" {
					answers = append(answers, text)
				}
			}}
		s.reset()
		s.turn(context.Background(), "do it")
		if len(answers) != 1 || answers[0] != "Here is what I know." {
			t.Errorf("%s: answers %q", name, answers)
		}
		if want := min(limit, stopAfter) + 1; calls != want {
			t.Errorf("%s: %d model calls, want %d", name, calls, want)
		}
		if !strings.Contains(last, "no tools are available now") {
			t.Errorf("%s: the model was not told to answer", name)
		}
		if h := s.history[len(s.history)-1]; h.Role != "assistant" || len(h.ToolCalls) != 0 || strings.Contains(fmt.Sprint(s.history), "no tools are available now") {
			t.Errorf("%s: the note must not stay in the history", name)
		}
		model.Close()
	}
}
