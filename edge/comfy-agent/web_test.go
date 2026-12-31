package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// webFakes returns the page's server wired to a pretend ComfyUI and a model
// that answers "hello", or, for the message "wait", only when released.
func webFakes(t *testing.T) *httptest.Server {
	t.Helper()
	comfy, _ := memoryFakes(t)
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if strings.Contains(string(b), `"content":"wait"`) {
			select {
			case <-r.Context().Done():
			case <-time.After(10 * time.Second):
			}
			return
		}
		fmt.Fprint(w, `{"choices":[{"message":{"content":"hello"}}]}`)
	}))
	t.Cleanup(model.Close)
	s := &session{llm: &LLM{base: model.URL, hc: newHTTPClient(20 * time.Second)}, tools: &Tools{comfy: comfy}, maxSteps: 3}
	c := newWebChat(s, []string{"127.0.0.1"})
	s.reset()
	srv := httptest.NewServer(c.handler())
	t.Cleanup(srv.Close)
	return srv
}

func post(t *testing.T, srv *httptest.Server, path, body string, change func(*http.Request)) int {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, srv.URL+path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", srv.URL)
	if change != nil {
		change(req)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

type pollReply struct {
	Epoch  int64   `json:"epoch"`
	Since  int     `json:"since"`
	Busy   bool    `json:"busy"`
	Events []event `json:"events"`
}

// waitIdle polls the way the page does until no request is running.
func waitIdle(t *testing.T, srv *httptest.Server) pollReply {
	t.Helper()
	for i := 0; i < 50; i++ {
		resp, err := http.Get(srv.URL + "/events")
		if err != nil {
			t.Fatal(err)
		}
		var p pollReply
		err = json.NewDecoder(resp.Body).Decode(&p)
		resp.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		if !p.Busy {
			return p
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("the request never finished")
	return pollReply{}
}

func TestWebChat(t *testing.T) {
	srv := webFakes(t)
	if code := post(t, srv, "/send", `{"text":"hi"}`, nil); code != 200 {
		t.Fatalf("send: %d", code)
	}
	p := waitIdle(t, srv)
	last := p.Events[len(p.Events)-1]
	if p.Events[0] != (event{"user", "hi"}) || last != (event{"answer", "hello"}) {
		t.Fatalf("got %v", p.Events)
	}
	if code := post(t, srv, "/send", `{"text":"wait"}`, nil); code != 200 {
		t.Fatalf("send: %d", code)
	}
	if code := post(t, srv, "/send", `{"text":"second"}`, nil); code != http.StatusConflict {
		t.Errorf("a second message while busy: want 409, got %d", code)
	}
	if code := post(t, srv, "/new", `{}`, nil); code != http.StatusConflict {
		t.Errorf("new chat while busy: want 409, got %d", code)
	}
	post(t, srv, "/stop", `{}`, nil)
	p = waitIdle(t, srv)
	if got := p.Events[len(p.Events)-1]; got != (event{"notice", "Stopped."}) {
		t.Errorf("after stop: %v", got)
	}
	before := p.Epoch
	if code := post(t, srv, "/new", `{}`, nil); code != 200 {
		t.Fatalf("new: %d", code)
	}
	if p = waitIdle(t, srv); p.Epoch == before || len(p.Events) != 0 {
		t.Errorf("a new chat must be empty with a new number: %+v", p)
	}
}

func TestWebRefusesOtherSites(t *testing.T) {
	srv := webFakes(t)
	cases := map[string]func(*http.Request){
		"another site's origin": func(r *http.Request) { r.Header.Set("Origin", "http://evil.example") },
		"no origin":             func(r *http.Request) { r.Header.Del("Origin") },
		"form post":             func(r *http.Request) { r.Header.Set("Content-Type", "text/plain") },
		"unknown host name": func(r *http.Request) {
			r.Host = "evil.example"
			r.Header.Set("Origin", "http://evil.example")
		},
	}
	for name, change := range cases {
		if code := post(t, srv, "/send", `{"text":"hi"}`, change); code != http.StatusForbidden {
			t.Errorf("%s: want 403, got %d", name, code)
		}
	}
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/events", nil)
	req.Host = "evil.example"
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("reading under another host name: want 403, got %d", resp.StatusCode)
	}
	if p := waitIdle(t, srv); len(p.Events) != 0 {
		t.Errorf("a refused request still reached the chat: %v", p.Events)
	}
}

func TestAboutNamesThisCopyAndItsComfyUI(t *testing.T) {
	c := newWebChat(&session{tools: &Tools{comfy: &Comfy{base: "http://127.0.0.1:8190"}}}, []string{"127.0.0.1"})
	c.name = "no vault"
	srv := httptest.NewServer(c.handler())
	defer srv.Close()
	resp, err := http.Get(srv.URL + "/about")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var got map[string]string
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
		t.Fatal(err)
	}
	if got["name"] != "no vault" || got["comfyPort"] != "8190" {
		t.Errorf("about = %v", got)
	}
	for base, want := range map[string]string{"http://pc": "80", "https://pc": "443", "http://pc:8188": "8188"} {
		if p := portOf(base); p != want {
			t.Errorf("portOf(%q) = %q, want %q", base, p, want)
		}
	}
}

func TestNewComfyUIHasNoWorkflowsYet(t *testing.T) {
	status := http.StatusNotFound
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "Directory not found", status)
	}))
	defer srv.Close()
	c := &Comfy{base: srv.URL, hc: srv.Client()}
	if list, err := c.ListWorkflows(); err != nil || len(list) != 0 {
		t.Errorf("missing folder: %v, %v", list, err)
	}
	status = http.StatusInternalServerError
	if _, err := c.ListWorkflows(); err == nil {
		t.Error("a server error must not look like an empty list")
	}
}
