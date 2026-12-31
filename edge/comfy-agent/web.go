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
	"net/url"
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

type webChat struct {
	s     *session
	hosts []string
	name  string // which copy of the helper this is, shown in the page header
	chats *chatList

	mu      sync.Mutex
	epoch   int64  // changes whenever another conversation is shown
	current string // id of the conversation on screen
	events  []event
	busy    bool
	cancel  context.CancelFunc
	changed chan struct{} // closed and replaced whenever something changes
}

func newWebChat(s *session, hosts []string) *webChat {
	c := &webChat{s: s, hosts: hosts, chats: &chatList{comfy: s.tools.comfy}, epoch: time.Now().UnixMilli(), changed: make(chan struct{})}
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
	c.busy, c.cancel, c.current = false, nil, c.s.chatID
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
	mux.HandleFunc("GET /about", func(w http.ResponseWriter, r *http.Request) {
		reply(w, map[string]string{"name": c.name, "comfyPort": portOf(c.s.tools.comfy.base)})
	})
	mux.HandleFunc("POST /send", c.send)
	mux.HandleFunc("POST /new", func(w http.ResponseWriter, r *http.Request) {
		c.swap(w, func() error { c.s.reset(); return nil })
	})
	mux.HandleFunc("GET /chats", func(w http.ResponseWriter, r *http.Request) {
		list, err := c.chats.all()
		if err != nil {
			http.Error(w, "Could not list the chats: "+err.Error(), http.StatusBadGateway)
			return
		}
		c.mu.Lock()
		current := c.current
		c.mu.Unlock()
		reply(w, map[string]any{"chats": list, "current": current})
	})
	mux.HandleFunc("POST /open", func(w http.ResponseWriter, r *http.Request) {
		if id, ok := chatID(w, r); ok {
			c.swap(w, func() error { return c.s.open(id) })
		}
	})
	mux.HandleFunc("POST /delete", func(w http.ResponseWriter, r *http.Request) {
		id, ok := chatID(w, r)
		if !ok {
			return
		}
		c.mu.Lock()
		current := c.current
		c.mu.Unlock()
		if id == current {
			c.swap(w, func() error {
				if err := c.s.tools.comfy.deleteChat(id); err != nil {
					return err
				}
				c.s.reset()
				return nil
			})
			return
		}
		if err := c.s.tools.comfy.deleteChat(id); err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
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

// portOf gives the port of an address checkBase has accepted.
func portOf(base string) string {
	u, err := url.Parse(base)
	if err != nil {
		return ""
	}
	if p := u.Port(); p != "" {
		return p
	}
	if u.Scheme == "https" {
		return "443"
	}
	return "80"
}

func chatID(w http.ResponseWriter, r *http.Request) (string, bool) {
	var in struct {
		ID string `json:"id"`
	}
	if json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&in) != nil || !chatIDRE.MatchString(in.ID) {
		http.Error(w, "That is not a saved chat.", http.StatusBadRequest)
		return "", false
	}
	return in.ID, true
}

// swap replaces the conversation on screen with whatever change leaves in
// the session. On an error the conversation stays as it was.
func (c *webChat) swap(w http.ResponseWriter, change func() error) {
	if _, ok := c.begin(); !ok {
		http.Error(w, "A request is still running. Stop it first.", http.StatusConflict)
		return
	}
	defer c.end()
	if err := change(); err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	c.mu.Lock()
	c.events = append([]event{}, c.s.log...)
	c.epoch = max(c.epoch+1, time.Now().UnixMilli())
	c.mu.Unlock()
	reply(w, map[string]bool{"ok": true})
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
func serve(s *session, addr, hosts, name string) {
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
	c.name = name
	s.reset()
	fmt.Printf("The chat page is at http://%s (names it answers to: %s).\nClosing this window stops it.\n", ln.Addr(), strings.Join(names, ", "))
	srv := &http.Server{Handler: c.handler(), ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second}
	fmt.Fprintln(os.Stderr, srv.Serve(ln))
	os.Exit(1)
}
