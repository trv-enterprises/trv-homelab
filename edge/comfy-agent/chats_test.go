package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestSavedChats(t *testing.T) {
	comfy, files := memoryFakes(t)
	var asked string
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		asked = string(b)
		fmt.Fprint(w, `{"choices":[{"message":{"content":"hello"}}]}`)
	}))
	t.Cleanup(model.Close)
	newSession := func() *session {
		s := &session{llm: &LLM{base: model.URL, hc: newHTTPClient(5 * time.Second)}, tools: &Tools{comfy: comfy},
			maxSteps: 3, prompt: "INSTRUCTIONS", keep: true, show: func(string, string) {}}
		s.reset()
		return s
	}
	list := &chatList{comfy: comfy}
	a := newSession()
	a.turn(context.Background(), "make a fox")
	id := a.chatID
	if got, err := list.all(); err != nil || len(got) != 1 || got[0].ID != id || got[0].Title != "make a fox" {
		t.Fatalf("list: %v %v", got, err)
	}
	if strings.Contains(files[chatPath(id)], "INSTRUCTIONS") {
		t.Error("the instructions must not be stored: a reopened chat gets the current ones")
	}

	b := newSession()
	if err := b.open(id); err != nil {
		t.Fatal(err)
	}
	b.turn(context.Background(), "make it blue")
	if !strings.Contains(asked, "make a fox") || strings.Count(asked, "INSTRUCTIONS") != 1 {
		t.Errorf("the reopened chat did not reach the model whole: %s", asked)
	}
	if b.chatID != id {
		t.Error("continuing a chat should keep its file")
	}
	// a's copy is now old: it must not overwrite what b saved.
	a.turn(context.Background(), "and a hat")
	if a.chatID == id || !strings.Contains(files[chatPath(id)], "make it blue") {
		t.Error("a session with an old copy overwrote the chat")
	}
	var kept savedChat
	if err := json.Unmarshal([]byte(files[chatPath(a.chatID)]), &kept); err != nil || userLines(kept.Events) != "make a fox|and a hat" {
		t.Errorf("the branched chat should hold only its own messages: %v %v", kept.Events, err)
	}
	if err := comfy.deleteChat(id); err != nil || files[chatPath(id)] != "" {
		t.Errorf("delete: %v", err)
	}
	for _, bad := range []string{"../memory", "", "20260101-000000-zzzz", "a/b"} {
		if _, err := comfy.readChat(bad); err == nil {
			t.Errorf("%q must be refused", bad)
		}
		if err := comfy.deleteChat(bad); err == nil {
			t.Errorf("deleting %q must be refused", bad)
		}
	}
}

func userLines(events []event) string {
	var out []string
	for _, e := range events {
		if e.Kind == "user" {
			out = append(out, e.Text)
		}
	}
	return strings.Join(out, "|")
}

func TestModelCannotReachChats(t *testing.T) {
	tools := &Tools{comfy: &Comfy{}, hub: &Hub{}}
	b, _ := json.Marshal(tools.Defs())
	if strings.Contains(string(b), "chat") {
		t.Error("no tool may offer the saved chats to the model")
	}
}
