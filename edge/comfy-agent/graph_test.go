package main

import (
	"encoding/json"
	"strings"
	"testing"
)

const testCatalog = `{
 "Loader": {"input": {"required": {"ckpt_name": [["a.safetensors", "sub\\b.safetensors"], {}]}},
   "input_order": {"required": ["ckpt_name"]}, "output": ["MODEL", "CLIP"], "output_name": ["MODEL", "CLIP"]},
 "Encode": {"input": {"required": {"text": ["STRING", {"multiline": true}], "clip": ["CLIP", {}]}},
   "input_order": {"required": ["text", "clip"]}, "output": ["CONDITIONING"], "output_name": ["CONDITIONING"]},
 "Sampler": {"input": {"required": {"model": ["MODEL", {}], "positive": ["CONDITIONING", {}],
     "steps": ["INT", {"default": 20, "min": 1, "max": 100}], "cfg": ["FLOAT", {"default": 8.0, "min": 0, "max": 30}],
     "mode": ["COMBO", {"options": ["fast", 8]}]}},
   "input_order": {"required": ["model", "positive", "steps", "cfg", "mode"]}, "output": ["IMAGE"], "output_name": ["IMAGE"]},
 "Save": {"input": {"required": {"images": ["IMAGE", {}],
     "format": ["COMFY_DYNAMICCOMBO_V3", {"options": [{"key": "png", "inputs": {"required": {"depth": ["COMBO", {"options": ["8-bit", "16-bit"]}]}}}, {"key": "jpg", "inputs": {"required": {}}}]}]},
     "optional": {"refs": ["COMFY_AUTOGROW_V3", {"template": {"names": ["image_1", "image_2"]}}]}},
   "input_order": {"required": ["images", "format"], "optional": ["refs"]}, "output": [], "output_name": [], "output_node": true},
 "Cloud": {"input": {"required": {}}, "output": ["IMAGE"], "output_name": ["IMAGE"], "api_node": true}
}`

func catalog(t *testing.T) map[string]*NodeDef {
	t.Helper()
	nodes, err := parseCatalog([]byte(testCatalog))
	if err != nil {
		t.Fatal(err)
	}
	return nodes
}

func graph(t *testing.T, s string) Graph {
	t.Helper()
	var g Graph
	if err := json.Unmarshal([]byte(s), &g); err != nil {
		t.Fatal(err)
	}
	return g
}

const good = `{
 "1": {"class_type": "Loader", "inputs": {"ckpt_name": "sub\\b.safetensors"}},
 "2": {"class_type": "Encode", "inputs": {"text": "a fox", "clip": ["1", 1]}},
 "3": {"class_type": "Sampler", "inputs": {"model": ["1", 0], "positive": ["2", 0], "steps": 20, "cfg": 7.5, "mode": 8}},
 "4": {"class_type": "Save", "inputs": {"images": ["3", 0], "format": "png", "format.depth": "16-bit", "refs.image_1": ["3", 0]}}
}`

func TestValidGraphPasses(t *testing.T) {
	if errs := ValidateGraph(graph(t, good), catalog(t)); len(errs) != 0 {
		t.Fatalf("expected no errors, got %v", errs)
	}
}

func TestValidationCatches(t *testing.T) {
	cases := []struct{ name, old, new, want string }{
		{"unknown node type", `"Loader"`, `"Nope"`, "unknown class_type"},
		{"outside-service node", `"Loader"`, `"Cloud"`, "outside service"},
		{"choice not in list", `sub\\b.safetensors`, `c.safetensors`, "one of the choices"},
		{"wrong output type", `"clip": ["1", 1]`, `"clip": ["1", 0]`, "needs CLIP"},
		{"output index out of range", `"model": ["1", 0]`, `"model": ["1", 5]`, "has 2 output(s)"},
		{"connection to a missing node", `"positive": ["2", 0]`, `"positive": ["9", 0]`, "does not exist"},
		{"number out of range", `"steps": 20`, `"steps": 500`, "at most 100"},
		{"fraction for a whole number", `"steps": 20`, `"steps": 2.5`, "whole number"},
		{"missing required input", `"cfg": 7.5, `, ``, `required input "cfg" is missing`},
		{"unknown input", `"cfg": 7.5`, `"cfg": 7.5, "bogus": 1`, "unknown input(s) bogus"},
		{"literal where a connection is needed", `"model": ["1", 0]`, `"model": "x"`, "a connection"},
		{"bad dynamic choice", `"format": "png"`, `"format": "gif"`, "allowed values: png, jpg"},
		{"bad dynamic sub-input", `"16-bit"`, `"4-bit"`, "one of the choices"},
		{"bad growing-list slot", `refs.image_1`, `refs.image_9`, "not a slot"},
		{"non-numeric id", `"4": {`, `"save": {`, "ids must be positive whole numbers"},
	}
	nodes := catalog(t)
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if !strings.Contains(good, c.old) {
				t.Fatalf("test setup: %q not in the base graph", c.old)
			}
			errs := ValidateGraph(graph(t, strings.Replace(good, c.old, c.new, 1)), nodes)
			if !strings.Contains(strings.Join(errs, "\n"), c.want) {
				t.Fatalf("want an error containing %q, got %v", c.want, errs)
			}
		})
	}
}

func TestNoOutputNodeAndLoop(t *testing.T) {
	nodes := catalog(t)
	errs := ValidateGraph(graph(t, `{"1": {"class_type": "Loader", "inputs": {"ckpt_name": "a.safetensors"}}}`), nodes)
	if !strings.Contains(strings.Join(errs, "\n"), "no output node") {
		t.Fatalf("want a missing-output error, got %v", errs)
	}
	nodes["Pass"] = &NodeDef{Name: "Pass", OutputNode: true, Outputs: []string{"IMAGE"},
		Inputs: []InputSpec{{Name: "in", Type: "IMAGE", Required: true}}}
	errs = ValidateGraph(graph(t, `{"1": {"class_type": "Pass", "inputs": {"in": ["2", 0]}}, "2": {"class_type": "Pass", "inputs": {"in": ["1", 0]}}}`), nodes)
	if !strings.Contains(strings.Join(errs, "\n"), "form a loop") {
		t.Fatalf("want a loop error, got %v", errs)
	}
}

func TestAnyTypeInputNeedsConnection(t *testing.T) {
	nodes := catalog(t)
	nodes["Switch"] = &NodeDef{Name: "Switch", OutputNode: true,
		Inputs: []InputSpec{{Name: "on_false", Type: "COMFY_MATCHTYPE_V3", Required: true}}}
	errs := ValidateGraph(graph(t, `{"1": {"class_type": "Switch", "inputs": {"on_false": "text"}}}`), nodes)
	if !strings.Contains(strings.Join(errs, "\n"), "primitive node") {
		t.Fatalf("a plain value would be lost in the editor; want an error, got %v", errs)
	}
}

func TestValidName(t *testing.T) {
	for _, ok := range []string{"fox video", "a", "LTX_t2v-2"} {
		if !validName(ok) {
			t.Errorf("%q should be accepted", ok)
		}
	}
	for _, bad := range []string{"", "../x", "a/b", `a\b`, "x.json", ".hidden", " lead", "trail ", "a:b", strings.Repeat("a", 64)} {
		if validName(bad) {
			t.Errorf("%q should be rejected", bad)
		}
	}
}

func TestReadWorkflowPathStaysInside(t *testing.T) {
	c := &Comfy{base: "http://127.0.0.1:1", hc: newHTTPClient(1)}
	for _, bad := range []string{"../comfy.settings.json", "a/../../x.json", "/etc/x.json", "x.txt", "a//b.json", ""} {
		if _, err := c.ReadWorkflow(bad); err == nil || !strings.Contains(err.Error(), "path must") {
			t.Errorf("%q: want a path error, got %v", bad, err)
		}
	}
}

func TestSummarizeEditorFormat(t *testing.T) {
	ui := `{"nodes": [{"id": 5, "type": "Encode", "title": "Prompt", "mode": 4, "inputs": [{"name": "clip", "link": 7}], "widgets_values": ["a fox"]},
	  {"id": 9, "type": "abc-uuid", "inputs": []}], "links": [[7, 1, 1, 5, 0, "CLIP"]],
	  "definitions": {"subgraphs": [{"id": "abc-uuid", "name": "Inner", "nodes": [{"id": 2, "type": "Loader", "inputs": [{"name": "x", "link": 3}]}],
	    "links": [{"id": 3, "origin_id": -10, "origin_slot": 0, "target_id": 2, "target_slot": 0}]}]}}`
	out := SummarizeWorkflow([]byte(ui), nil)
	for _, want := range []string{`[5] Encode "Prompt" (bypassed)`, `values: ["a fox"]`, "clip<-1:1", `subgraph "Inner"`, `Inside subgraph "Inner"`, "x<--10:0"} {
		if !strings.Contains(out, want) {
			t.Errorf("summary lacks %q:\n%s", want, out)
		}
	}
	if out := SummarizeWorkflow([]byte(ui), catalog(t)); !strings.Contains(out, "[9] subgraph") || !strings.Contains(out, "[5] Encode \"Prompt\"") {
		t.Errorf("installed types and subgraphs must not be flagged:\n%s", out)
	}
	missing := strings.Replace(ui, `"type": "Loader"`, `"type": "CustomThing"`, 1)
	if out := SummarizeWorkflow([]byte(missing), catalog(t)); !strings.Contains(out, "CustomThing (NOT AVAILABLE HERE") {
		t.Errorf("a type missing from the catalog must be flagged:\n%s", out)
	}
	if !strings.HasPrefix(SummarizeWorkflow([]byte(good), nil), "API format:") {
		t.Error("an API-format file should be returned as API format")
	}
}
