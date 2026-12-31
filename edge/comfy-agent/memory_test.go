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

func memoryFakes(t *testing.T) (*Comfy, map[string]string) {
	t.Helper()
	files := map[string]string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(r.URL.Path, "/userdata/")
		if r.URL.Path == "/userdata" {
			list := []map[string]any{}
			for f, body := range files {
				if rest, ok := strings.CutPrefix(f, r.URL.Query().Get("dir")+"/"); ok {
					list = append(list, map[string]any{"path": rest, "size": len(body), "modified": 1})
				}
			}
			_ = json.NewEncoder(w).Encode(list)
			return
		}
		if r.Method == http.MethodDelete {
			delete(files, name)
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if r.Method == http.MethodPost {
			b, _ := io.ReadAll(r.Body)
			files[name] = string(b)
			return
		}
		body, ok := files[name]
		if !ok {
			http.NotFound(w, r)
			return
		}
		fmt.Fprint(w, body)
	}))
	t.Cleanup(srv.Close)
	return &Comfy{base: srv.URL, hc: newHTTPClient(5 * time.Second)}, files
}

func TestMemory(t *testing.T) {
	comfy, files := memoryFakes(t)
	a, b := &Tools{comfy: comfy}, &Tools{comfy: comfy}

	if out := a.saveMemory("x"); !strings.Contains(out, "Call get_memory first") {
		t.Fatalf("a save before any read must be refused: %s", out)
	}
	if out := a.getMemory(); out != "Memory is empty." {
		t.Fatalf("got %q", out)
	}
	b.getMemory()
	if out := a.saveMemory("- likes 720p\n- fox"); !strings.Contains(out, "+ - likes 720p") {
		t.Fatalf("the change should be shown: %s", out)
	}
	// b read the file before a changed it.
	if out := b.saveMemory("- b only"); !strings.Contains(out, "changed by another session") || !strings.Contains(out, "likes 720p") {
		t.Fatalf("a save from an old copy must be refused with the current text: %s", out)
	}
	if files[memoryFile] != "- likes 720p\n- fox" {
		t.Fatalf("refused save still wrote: %q", files[memoryFile])
	}
	if out := b.saveMemory("- likes 720p\n- b too"); !strings.Contains(out, "- - fox") || !strings.Contains(out, "+ - b too") {
		t.Fatalf("got %s", out)
	}
	if files[memoryPrevious] != "- likes 720p\n- fox" {
		t.Errorf("previous version not kept: %q", files[memoryPrevious])
	}
}

func TestMemorySizeLimit(t *testing.T) {
	comfy, files := memoryFakes(t)
	tools := &Tools{comfy: comfy}
	tools.getMemory()
	if out := tools.saveMemory(strings.Repeat("é", maxMemoryChars)); !strings.HasPrefix(out, "Memory saved") {
		t.Fatalf("exactly the limit must fit (characters, not bytes): %s", out)
	}
	before := files[memoryFile]
	out := tools.saveMemory(strings.Repeat("é", maxMemoryChars+1))
	if !strings.Contains(out, "size exceeded: 4001 characters, maximum 4000") || files[memoryFile] != before {
		t.Fatalf("over the limit must change nothing: %s", out)
	}
}
