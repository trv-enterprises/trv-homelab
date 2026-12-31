package main

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"unicode/utf8"
)

// Memory is one small text file in ComfyUI's user folder. The model reads
// all of it and replaces all of it; this program enforces the size, keeps
// the version before the last save, and refuses a save based on an old copy.

const (
	memoryFile     = "agent/memory.md"
	memoryPrevious = "agent/memory.previous.md"
	maxMemoryChars = 4000
)

// readUserFile returns "" when the file does not exist.
func (c *Comfy) readUserFile(path string) (string, error) {
	resp, err := c.hc.Get(c.base + "/userdata/" + url.PathEscape(path))
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return "", err
	}
	switch resp.StatusCode {
	case http.StatusOK:
		return string(body), nil
	case http.StatusNotFound:
		return "", nil
	}
	return "", fmt.Errorf("ComfyUI answered %s for %s", resp.Status, path)
}

func (c *Comfy) writeUserFile(path, content string) error {
	resp, err := c.hc.Post(c.base+"/userdata/"+url.PathEscape(path)+"?overwrite=true", "text/plain; charset=utf-8", strings.NewReader(content))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("ComfyUI answered %s when saving %s", resp.Status, path)
	}
	return nil
}

// LoadMemory reads the file and remembers what was seen, so a later save can
// tell whether another session has changed it since.
func (t *Tools) LoadMemory() (string, error) {
	text, err := t.comfy.readUserFile(memoryFile)
	if err != nil {
		return "", err
	}
	t.memorySeen, t.memoryRead = text, true
	return text, nil
}

func memoryText(text string) string {
	n := utf8.RuneCountInString(text)
	if n == 0 {
		return "Memory is empty."
	}
	if n > maxMemoryChars { // only possible after an edit by hand
		text = truncate(text, maxMemoryChars) + "\n[cut off here: the file is over the limit]"
	}
	return fmt.Sprintf("Memory (%d of %d characters):\n%s", n, maxMemoryChars, text)
}

func (t *Tools) getMemory() string {
	text, err := t.LoadMemory()
	if err != nil {
		return "Error: " + err.Error()
	}
	return memoryText(text)
}

func (t *Tools) saveMemory(content string) string {
	content = strings.TrimSpace(strings.ReplaceAll(content, "\r\n", "\n"))
	if n := utf8.RuneCountInString(content); n > maxMemoryChars {
		return fmt.Sprintf("Error: size exceeded: %d characters, maximum %d. Nothing was saved. Shorten or merge entries and save again.", n, maxMemoryChars)
	}
	change, err := t.replaceMemory(content)
	if err != nil {
		return "Error: " + err.Error()
	}
	return change
}

func (t *Tools) replaceMemory(content string) (string, error) {
	current, err := t.comfy.readUserFile(memoryFile)
	if err != nil {
		return "", err
	}
	if !t.memoryRead {
		return "", errors.New("memory has not been read yet. Call get_memory first, then save the full text with your change")
	}
	if current != t.memorySeen {
		t.memorySeen = current
		return "", errors.New("memory was changed by another session since you read it. Nothing was saved. Add your change to the current text below and save again.\n" + memoryText(current))
	}
	if content == current {
		return "No change: memory already says exactly that.", nil
	}
	if current != "" {
		if err := t.comfy.writeUserFile(memoryPrevious, current); err != nil {
			return "", fmt.Errorf("could not keep the previous version, so nothing was saved: %w", err)
		}
	}
	if err := t.comfy.writeUserFile(memoryFile, content); err != nil {
		return "", err
	}
	t.memorySeen = content
	return fmt.Sprintf("Memory saved (%d of %d characters). Changes:\n%s", utf8.RuneCountInString(content), maxMemoryChars, lineChanges(current, content)), nil
}

// lineChanges lists the lines removed and added, for the person watching.
func lineChanges(before, after string) string {
	count := map[string]int{}
	for _, l := range strings.Split(before, "\n") {
		count[l]++
	}
	var added, removed []string
	for _, l := range strings.Split(after, "\n") {
		if count[l] > 0 {
			count[l]--
		} else if strings.TrimSpace(l) != "" {
			added = append(added, "+ "+l)
		}
	}
	for _, l := range strings.Split(before, "\n") {
		if count[l] > 0 {
			count[l]--
			if strings.TrimSpace(l) != "" {
				removed = append(removed, "- "+l)
			}
		}
	}
	if len(added)+len(removed) == 0 {
		return "(only order or spacing)"
	}
	return strings.Join(append(removed, added...), "\n")
}
