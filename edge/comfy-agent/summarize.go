package main

import (
	"encoding/json"
	"fmt"
	"strings"
)

type uiInput struct {
	Name string `json:"name"`
	Link *int   `json:"link"`
}

type uiNode struct {
	ID      json.RawMessage `json:"id"`
	Type    string          `json:"type"`
	Title   string          `json:"title"`
	Mode    int             `json:"mode"`
	Inputs  []uiInput       `json:"inputs"`
	Widgets json.RawMessage `json:"widgets_values"`
	Named   map[string]any  `json:"widgets_values_named"`
}

type uiGraph struct {
	Nodes []uiNode          `json:"nodes"`
	Links []json.RawMessage `json:"links"`
}

type uiWorkflow struct {
	uiGraph
	Definitions struct {
		Subgraphs []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
			uiGraph
		} `json:"subgraphs"`
	} `json:"definitions"`
}

// SummarizeWorkflow turns a saved workflow into a short text the model can
// read. A file in the editor's layout format is far too large to pass on
// whole, so each node becomes a few lines: type, widget values, connections.
func SummarizeWorkflow(body []byte, nodes map[string]*NodeDef) string {
	var g Graph
	if json.Unmarshal(body, &g) == nil && len(g) > 0 && isAPIGraph(g) {
		pretty, _ := json.MarshalIndent(g, "", " ")
		return "API format:\n" + string(pretty)
	}
	var wf uiWorkflow
	if err := json.Unmarshal(body, &wf); err != nil || len(wf.Nodes) == 0 {
		return "This file is not a workflow this tool can read."
	}
	if g, ok := fromEditor(wf, nodes); ok {
		pretty, _ := json.MarshalIndent(g, "", " ")
		return "Shown in API format:\n" + string(pretty)
	}
	names := map[string]string{}
	for _, sg := range wf.Definitions.Subgraphs {
		names[sg.ID] = sg.Name
	}
	var b strings.Builder
	b.WriteString("Editor-format workflow. Values are given by input name where the file has them; otherwise they are listed in on-screen order without names, and node_info gives the input names in the same order (link-only inputs excluded).\n")
	writeUIGraph(&b, wf.uiGraph, names, nodes)
	for _, sg := range wf.Definitions.Subgraphs {
		fmt.Fprintf(&b, "\nInside subgraph %q:\n", sg.Name)
		writeUIGraph(&b, sg.uiGraph, names, nodes)
	}
	return b.String()
}

// noteTypes exist only in the editor; they hold text and do no work.
var noteTypes = map[string]bool{"MarkdownNote": true, "Note": true}

func isAPIGraph(g Graph) bool {
	for _, n := range g {
		if n.ClassType == "" || n.Inputs == nil {
			return false
		}
	}
	return true
}

func writeUIGraph(b *strings.Builder, g uiGraph, subgraphNames map[string]string, nodes map[string]*NodeDef) {
	origin := map[int]string{}
	for _, raw := range g.Links {
		var arr []json.RawMessage
		if json.Unmarshal(raw, &arr) == nil && len(arr) >= 3 {
			var id int
			if json.Unmarshal(arr[0], &id) == nil {
				origin[id] = fmt.Sprintf("%s:%s", arr[1], arr[2])
			}
			continue
		}
		var obj struct {
			ID         int             `json:"id"`
			OriginID   json.RawMessage `json:"origin_id"`
			OriginSlot int             `json:"origin_slot"`
		}
		if json.Unmarshal(raw, &obj) == nil && obj.OriginID != nil {
			origin[obj.ID] = fmt.Sprintf("%s:%d", obj.OriginID, obj.OriginSlot)
		}
	}
	for _, n := range g.Nodes {
		typ := n.Type
		if name, ok := subgraphNames[typ]; ok {
			typ = fmt.Sprintf("subgraph %q", name)
		} else if def, known := nodes[typ]; nodes != nil && !noteTypes[typ] && (!known || def.APINode) {
			typ += " (NOT AVAILABLE HERE: do not use this node type)"
		}
		fmt.Fprintf(b, "[%s] %s", n.ID, typ)
		if n.Title != "" {
			fmt.Fprintf(b, " %q", n.Title)
		}
		switch n.Mode {
		case 2:
			b.WriteString(" (muted)")
		case 4:
			b.WriteString(" (bypassed)")
		}
		b.WriteString("\n")
		if len(n.Named) > 0 {
			j, _ := json.Marshal(n.Named)
			fmt.Fprintf(b, "   values: %s\n", truncate(string(j), 400))
		} else if len(n.Widgets) > 0 && string(n.Widgets) != "[]" && string(n.Widgets) != "null" {
			fmt.Fprintf(b, "   values: %s\n", truncate(string(n.Widgets), 300))
		}
		var ins []string
		for _, in := range n.Inputs {
			if in.Link != nil {
				if o, ok := origin[*in.Link]; ok {
					ins = append(ins, in.Name+"<-"+o)
				}
			}
		}
		if len(ins) > 0 {
			fmt.Fprintf(b, "   in (input<-node:output): %s\n", strings.Join(ins, ", "))
		}
	}
}
