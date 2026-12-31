package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestTemplates(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/templates/index.json":
			fmt.Fprint(w, `[{"title":"Image","templates":[
			 {"name":"image_qwen_2_1_t2i","title":"Qwen Image 2.1","description":"text to image","date":"2026-09-20","openSource":true},
			 {"name":"old_one","title":"Older qwen example","date":"2024-01-01"},
			 {"name":"api_paid","title":"Qwen paid","openSource":false},
			 {"name":"mislabeled","title":"Mislabeled","openSource":true},
			 {"name":"../userdata/x","title":"Qwen bad name","openSource":true}]}]`)
		case "/templates/image_qwen_2_1_t2i.json":
			fmt.Fprint(w, `{"nodes":[{"id":1,"type":"sub"}],"links":[],"definitions":{"subgraphs":[{"id":"sub","name":"Inner","links":[],"nodes":[
			 {"id":2,"type":"Loader","widgets_values":["have.safetensors"],"properties":{"models":[
			  {"name":"have.safetensors","directory":"vae","url":"https://huggingface.co/Org/repo/resolve/main/have.safetensors"},
			  {"name":"need.safetensors","directory":"vae","url":"https://huggingface.co/Org/repo/resolve/main/need.safetensors"}]}}]}]}}`)
		case "/templates/mislabeled.json":
			fmt.Fprint(w, `{"nodes":[{"id":1,"type":"Cloud"}],"links":[]}`)
		case "/models/vae":
			fmt.Fprint(w, `["sub\\have.safetensors"]`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	tools := &Tools{comfy: &Comfy{base: srv.URL, hc: newHTTPClient(5 * time.Second), nodes: catalog(t)}}

	out := tools.searchTemplates("Qwen")
	if !strings.Contains(out, "image_qwen_2_1_t2i") || !strings.Contains(out, "old_one") {
		t.Errorf("local templates missing:\n%s", out)
	}
	if strings.Contains(out, "api_paid") || strings.Contains(out, "userdata") {
		t.Errorf("paid or badly named templates must not be listed:\n%s", out)
	}
	if out := tools.searchTemplates("qwen-image 2.1"); !strings.HasPrefix(out, "image_qwen_2_1_t2i") {
		t.Errorf("separators should not matter: %s", out)
	}
	if out := tools.searchTemplates("qwen 2.1 zebra"); !strings.HasPrefix(out, "(No template has all") || !strings.Contains(out, "image_qwen_2_1_t2i") {
		t.Errorf("closest templates should be offered: %s", out)
	}
	if out := tools.templatesFor(`{"query":"qwen"}`); !strings.Contains(out, "image_qwen_2_1_t2i") {
		t.Errorf("templates should go with a node search: %s", out)
	}
	if out := tools.templatesFor(`{"query":"zebra"}`) + tools.templatesFor(`{"output_type":"MODEL"}`); out != "" {
		t.Errorf("nothing to add, got %s", out)
	}
	out = tools.readTemplate("image_qwen_2_1_t2i")
	for _, want := range []string{"vae/have.safetensors: installed", "vae/need.safetensors: NOT INSTALLED (from Org/repo)", `Inside subgraph "Inner"`, "stand in for a missing file:\nvae: sub\\have.safetensors"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	for name, want := range map[string]string{"api_paid": "no template named", "../userdata/x": "no template named", "mislabeled": "paid online service"} {
		if out := tools.readTemplate(name); !strings.HasPrefix(out, "Error") || !strings.Contains(out, want) {
			t.Errorf("%s: got %s", name, out)
		}
	}
}
