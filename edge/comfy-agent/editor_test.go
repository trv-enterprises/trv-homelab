package main

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func TestEditorFormatRoundTrip(t *testing.T) {
	nodes := catalog(t)
	want := graph(t, good)
	body, err := ToEditor(want, nodes)
	if err != nil {
		t.Fatal(err)
	}
	var wf uiWorkflow
	if err := json.Unmarshal(body, &wf); err != nil {
		t.Fatal(err)
	}
	got, ok := fromEditor(wf, nodes)
	if !ok || !reflect.DeepEqual(got, want) {
		t.Fatalf("round trip changed the graph (ok=%v):\n%v\nwant\n%v", ok, got, want)
	}
	if out := SummarizeWorkflow(body, nodes); !strings.HasPrefix(out, "Shown in API format:") {
		t.Errorf("a file this program wrote should read back whole:\n%s", out)
	}
	// A bypassed node would be lost in API format, so that file is summarized.
	bypassed := strings.Replace(string(body), `"mode": 0`, `"mode": 4`, 1)
	if out := SummarizeWorkflow([]byte(bypassed), nodes); !strings.Contains(out, "(bypassed)") {
		t.Errorf("want a summary naming the bypassed node:\n%s", out)
	}
}

func TestEditorLinksAndSeed(t *testing.T) {
	nodes := catalog(t)
	nodes["Noise"] = &NodeDef{Name: "Noise", Outputs: []string{"NOISE"},
		Inputs: []InputSpec{{Name: "noise_seed", Type: "INT", Required: true}}}
	g := graph(t, good)
	g["5"] = GraphNode{ClassType: "Noise", Inputs: map[string]any{"noise_seed": 42.0}}
	body, err := ToEditor(g, nodes)
	if err != nil {
		t.Fatal(err)
	}
	var wf edWorkflow
	if err := json.Unmarshal(body, &wf); err != nil {
		t.Fatal(err)
	}
	byID := map[int]*edNode{}
	for _, n := range wf.Nodes {
		byID[n.ID] = n
	}
	if byID[5].Named[seedControl] != "fixed" {
		t.Error("a seed must be saved as fixed, or the editor randomizes it")
	}
	if len(wf.Links) != 5 {
		t.Fatalf("want 5 links, got %d", len(wf.Links))
	}
	for _, l := range wf.Links {
		id := int(l[0].(float64))
		in := byID[int(l[3].(float64))].Inputs[int(l[4].(float64))]
		if in.Link == nil || *in.Link != id {
			t.Errorf("link %d is not recorded on its input", id)
		}
		if out := byID[int(l[1].(float64))].Outputs[int(l[2].(float64))]; !reflect.DeepEqual(out.Links, []int{id}) && len(out.Links) < 2 {
			t.Errorf("link %d is not recorded on its output: %v", id, out.Links)
		}
	}
}
