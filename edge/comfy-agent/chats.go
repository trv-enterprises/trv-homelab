package main

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// Saved conversations: one file each in ComfyUI's user folder, written after
// every answer. They are for the person at the keyboard. The model has no
// tool that lists, reads or deletes them.

const chatFolder = "agent/chats"

var chatIDRE = regexp.MustCompile(`^[0-9]{8}-[0-9]{6}-[0-9a-f]{4}$`)

type event struct {
	Kind string `json:"kind"`
	Text string `json:"text"`
}

type savedChat struct {
	ID      string    `json:"id"`
	Title   string    `json:"title"`
	Updated string    `json:"updated"`
	Events  []event   `json:"events"`  // what was on screen
	History []Message `json:"history"` // what the model saw, without the instructions
}

type chatInfo struct {
	ID      string `json:"id"`
	Title   string `json:"title"`
	Updated string `json:"updated"`
}

func newChatID() string {
	b := make([]byte, 2)
	_, _ = rand.Read(b)
	return fmt.Sprintf("%s-%x", time.Now().Format("20060102-150405"), b)
}

func chatPath(id string) string { return chatFolder + "/" + id + ".json" }

func (c *Comfy) readChat(id string) (*savedChat, error) {
	if !chatIDRE.MatchString(id) {
		return nil, errors.New("that is not a saved chat")
	}
	body, err := c.readUserFile(chatPath(id))
	if err != nil || body == "" {
		return nil, err
	}
	var chat savedChat
	if err := json.Unmarshal([]byte(body), &chat); err != nil {
		return nil, fmt.Errorf("this saved chat is damaged: %w", err)
	}
	chat.ID = id
	return &chat, nil
}

func (c *Comfy) deleteChat(id string) error {
	if !chatIDRE.MatchString(id) {
		return errors.New("that is not a saved chat")
	}
	req, err := http.NewRequest(http.MethodDelete, c.base+"/userdata/"+url.PathEscape(chatPath(id)), nil)
	if err != nil {
		return err
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 300 && resp.StatusCode != http.StatusNotFound {
		return fmt.Errorf("ComfyUI answered %s when deleting the chat", resp.Status)
	}
	return nil
}

// chatList lists the saved chats, newest first. Titles are inside the files,
// so each file is read once and again only after it changes.
type chatList struct {
	comfy *Comfy
	mu    sync.Mutex
	seen  map[string]chatInfo // by file name and time of change
}

func (l *chatList) all() ([]chatInfo, error) {
	resp, err := l.comfy.hc.Get(l.comfy.base + "/userdata?dir=" + url.QueryEscape(chatFolder) + "&full_info=true")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusNotFound {
		return []chatInfo{}, nil // nothing saved yet
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("ComfyUI answered %s for the list of chats", resp.Status)
	}
	var files []struct {
		Path     string      `json:"path"`
		Modified json.Number `json:"modified"`
	}
	if err := json.Unmarshal(body, &files); err != nil {
		return nil, fmt.Errorf("list of chats: %w", err)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	now := map[string]chatInfo{}
	out := []chatInfo{}
	for _, f := range files {
		name := strings.ReplaceAll(f.Path, "\\", "/")
		id, ok := strings.CutSuffix(name[strings.LastIndex(name, "/")+1:], ".json")
		if !ok || !chatIDRE.MatchString(id) {
			continue
		}
		key := id + " " + f.Modified.String()
		info, known := l.seen[key]
		if !known {
			chat, err := l.comfy.readChat(id)
			if err != nil || chat == nil {
				info = chatInfo{ID: id, Title: "(could not be read)"}
				out = append(out, info)
				continue
			}
			info = chatInfo{ID: id, Title: chat.Title, Updated: chat.Updated}
		}
		now[key] = info
		out = append(out, info)
	}
	l.seen = now
	sort.Slice(out, func(i, j int) bool {
		if out[i].Updated != out[j].Updated {
			return out[i].Updated > out[j].Updated
		}
		return out[i].ID > out[j].ID
	})
	return out, nil
}

// say shows something and keeps it for the saved chat.
func (s *session) say(kind, text string) {
	if kind != "thinking" && kind != "thought" {
		s.log = append(s.log, event{kind, text})
	}
	s.show(kind, text)
}

// save writes the conversation. If another session has written to the same
// chat since this one last did, this one carries on under a new name rather
// than overwrite it.
func (s *session) save() {
	if !s.keep || len(s.log) == 0 {
		return
	}
	err := func() error {
		current, err := s.tools.comfy.readChat(s.chatID)
		if err != nil {
			return err
		}
		if current != nil && current.Updated != s.savedAt {
			s.chatID = newChatID()
		}
		title := ""
		for _, e := range s.log {
			if e.Kind == "user" {
				title = truncate(strings.Join(strings.Fields(e.Text), " "), 90)
				break
			}
		}
		stamp := time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
		body, err := json.Marshal(savedChat{ID: s.chatID, Title: title, Updated: stamp, Events: s.log, History: s.history[1:]})
		if err != nil {
			return err
		}
		if err := s.tools.comfy.writeUserFile(chatPath(s.chatID), string(body)); err != nil {
			return err
		}
		s.savedAt = stamp
		return nil
	}()
	if err != nil {
		s.show("notice", "This chat could not be saved: "+err.Error())
	}
}

// open makes a saved chat the current one, with today's instructions and
// memory in front of it.
func (s *session) open(id string) error {
	chat, err := s.tools.comfy.readChat(id)
	if err != nil {
		return err
	}
	if chat == nil {
		return errors.New("that chat no longer exists")
	}
	s.reset()
	s.chatID, s.savedAt, s.log = chat.ID, chat.Updated, chat.Events
	s.history = append(s.history, chat.History...)
	return nil
}
