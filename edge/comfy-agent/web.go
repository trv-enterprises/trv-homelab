package main

import (
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
)

// The chat page. It is another way to type to the same session code the
// terminal uses, and adds nothing to what the model can do. One conversation
// is shared by every browser that opens the page, and it carries on when a
// phone goes to sleep, because the work happens here and not in the request.

//go:embed web
var webFiles embed.FS

const (
	maxPrompt  = 16000 // characters in one typed message
	pollWindow = 25 * time.Second
)

type event struct {
	Kind string `json:"kind"`
	Text string `json:"text"`
}

type webChat struct {
	s     *session
	hosts []string

	mu      sync.Mutex
	epoch   int64 // changes with every new conversation
	events  []event
	busy    bool
	cancel  context.CancelFunc
	changed chan struct{} // closed and replaced whenever something changes
}

func newWebChat(s *session, hosts []string) *webChat {
	c := &webChat{s: s, hosts: hosts, epoch: time.Now().UnixMilli(), changed: make(chan struct{})}
	s.show = c.add
	return c
}

func (c *webChat) notify() { // caller holds mu
	close(c.changed)
	c.changed = make(chan struct{})
}

func (c *webChat) add(kind, text string) {
	if kind == "thinking" || kind == "thought" {
		return // the page shows its own timer
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.events = append(c.events, event{kind, text})
	c.notify()
}

// begin claims the session, or reports that a request is still running.
func (c *webChat) begin() (context.Context, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.busy {
		return nil, false
	}
	ctx, cancel := context.WithCancel(context.Background())
	c.busy, c.cancel = true, cancel
	c.notify()
	return ctx, true
}

func (c *webChat) end() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.cancel()
	c.busy, c.cancel = false, nil
	c.notify()
}

// guard refuses requests that did not come from this page. The page has no
// login (who can reach it is decided by the network), so without this any web
// site open in a browser here could post to it, or read it by pointing its
// own name at this address.
func (c *webChat) guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; img-src 'self'; manifest-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cache-Control", "no-store")
		host := r.Host
		if name, _, err := net.SplitHostPort(host); err == nil {
			host = name
		}
		if !contains(c.hosts, strings.ToLower(host)) {
			http.Error(w, "This address is not one the helper answers to.", http.StatusForbidden)
			return
		}
		if site := r.Header.Get("Sec-Fetch-Site"); site == "cross-site" && r.Header.Get("Sec-Fetch-Mode") != "navigate" {
			http.Error(w, "Refused: the request came from another site.", http.StatusForbidden)
			return
		}
		if r.Method == http.MethodPost {
			origin := r.Header.Get("Origin")
			kind, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
			if (origin != "http://"+r.Host && origin != "https://"+r.Host) || kind != "application/json" {
				http.Error(w, "Refused: the request did not come from the helper's own page.", http.StatusForbidden)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func (c *webChat) handler() http.Handler {
	files, err := fs.Sub(webFiles, "web")
	if err != nil {
		panic(err) // the folder is compiled in
	}
	mux := http.NewServeMux()
	mux.Handle("GET /", http.FileServerFS(files))
	mux.HandleFunc("GET /events", c.poll)
	mux.HandleFunc("GET /memory", func(w http.ResponseWriter, r *http.Request) {
		text, err := c.s.tools.comfy.readUserFile(memoryFile)
		if err != nil {
			http.Error(w, "Could not read the memory file: "+err.Error(), http.StatusBadGateway)
			return
		}
		reply(w, map[string]string{"text": memoryText(text)})
	})
	mux.HandleFunc("POST /send", c.send)
	mux.HandleFunc("POST /new", func(w http.ResponseWriter, r *http.Request) {
		if _, ok := c.begin(); !ok {
			http.Error(w, "A request is still running. Stop it first.", http.StatusConflict)
			return
		}
		c.mu.Lock()
		c.events, c.epoch = nil, max(c.epoch+1, time.Now().UnixMilli())
		c.mu.Unlock()
		c.s.reset()
		c.end()
		reply(w, map[string]bool{"ok": true})
	})
	mux.HandleFunc("POST /stop", func(w http.ResponseWriter, r *http.Request) {
		c.mu.Lock()
		if c.cancel != nil {
			c.cancel()
		}
		c.mu.Unlock()
		reply(w, map[string]bool{"ok": true})
	})
	return c.guard(mux)
}

func (c *webChat) send(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Text string `json:"text"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 8*maxPrompt)).Decode(&in); err != nil {
		http.Error(w, "The message could not be read.", http.StatusBadRequest)
		return
	}
	in.Text = strings.TrimSpace(in.Text)
	if n := len([]rune(in.Text)); n == 0 || n > maxPrompt {
		http.Error(w, fmt.Sprintf("A message must have 1 to %d characters.", maxPrompt), http.StatusBadRequest)
		return
	}
	ctx, ok := c.begin()
	if !ok {
		http.Error(w, "A request is still running. Wait for it or stop it.", http.StatusConflict)
		return
	}
	c.add("user", in.Text)
	go func() {
		defer c.end()
		c.s.turn(ctx, in.Text)
	}()
	reply(w, map[string]bool{"ok": true})
}

// poll returns the events after ?since, waiting a while when there are none.
func (c *webChat) poll(w http.ResponseWriter, r *http.Request) {
	var epoch int64
	var since int
	busy := r.URL.Query().Get("busy") == "true"
	_, _ = fmt.Sscan(r.URL.Query().Get("epoch"), &epoch)
	_, _ = fmt.Sscan(r.URL.Query().Get("since"), &since)
	timeout := time.NewTimer(pollWindow)
	defer timeout.Stop()
	expired := false
	for {
		c.mu.Lock()
		if epoch != c.epoch || since < 0 || since > len(c.events) {
			since = 0
		}
		if expired || epoch != c.epoch || since < len(c.events) || busy != c.busy {
			out := map[string]any{"epoch": c.epoch, "since": since, "busy": c.busy,
				"events": append([]event{}, c.events[since:]...)}
			c.mu.Unlock()
			reply(w, out)
			return
		}
		changed := c.changed
		c.mu.Unlock()
		select {
		case <-changed:
		case <-timeout.C:
			expired = true
		case <-r.Context().Done():
			return
		}
	}
}

func reply(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

// serve runs the page until the program is closed.
func serve(s *session, addr, hosts string) {
	names := []string{"localhost", "127.0.0.1"}
	for _, h := range strings.Split(hosts, ",") {
		if h = strings.ToLower(strings.TrimSpace(h)); h != "" {
			names = append(names, h)
		}
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		fmt.Fprintln(os.Stderr, "Could not open the chat page. Is the helper already running?", err)
		os.Exit(1)
	}
	c := newWebChat(s, names)
	s.reset()
	fmt.Printf("The chat page is at http://%s (names it answers to: %s).\nClosing this window stops it.\n", ln.Addr(), strings.Join(names, ", "))
	srv := &http.Server{Handler: c.handler(), ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second}
	fmt.Fprintln(os.Stderr, srv.Serve(ln))
	os.Exit(1)
}
