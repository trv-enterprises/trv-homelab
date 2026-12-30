package main

import (
	"encoding/json"
	"math"
	"sort"
	"strconv"
	"strings"
)

// The types below are the part of ComfyUI's editor format this program
// writes. Widget values are given by input name ("widgets_values_named"),
// never as the bare positional list, whose order depends on front-end rules
// that cannot be read from the catalog.

type edWidget struct {
	Name string `json:"name"`
}

type edInput struct {
	Name   string    `json:"name"`
	Type   string    `json:"type"`
	Widget *edWidget `json:"widget,omitempty"`
	Link   *int      `json:"link"`
}

type edOutput struct {
	Name  string `json:"name"`
	Type  string `json:"type"`
	Links []int  `json:"links"`
}

type edNode struct {
	ID         int            `json:"id"`
	Type       string         `json:"type"`
	Title      string         `json:"title,omitempty"`
	Pos        [2]int         `json:"pos"`
	Size       [2]int         `json:"size"`
	Flags      map[string]any `json:"flags"`
	Order      int            `json:"order"`
	Mode       int            `json:"mode"`
	Inputs     []edInput      `json:"inputs"`
	Outputs    []edOutput     `json:"outputs"`
	Properties map[string]any `json:"properties"`
	Named      map[string]any `json:"widgets_values_named,omitempty"`
}

type edWorkflow struct {
	LastNodeID int            `json:"last_node_id"`
	LastLinkID int            `json:"last_link_id"`
	Nodes      []*edNode      `json:"nodes"`
	Links      [][6]any       `json:"links"`
	Groups     []any          `json:"groups"`
	Config     map[string]any `json:"config"`
	Extra      map[string]any `json:"extra"`
	Version    float64        `json:"version"`
}

const seedControl = "control_after_generate"

// eachInput calls f for every input present in node, in catalog order, with
// the dynamic kinds resolved to the names actually used.
func eachInput(specs []InputSpec, prefix string, inputs map[string]any, f func(key string, spec InputSpec)) {
	for _, spec := range specs {
		key := prefix + spec.Name
		if spec.Type == "COMFY_AUTOGROW_V3" {
			var subs []string
			for name := range inputs {
				if strings.HasPrefix(name, key+".") {
					subs = append(subs, name)
				}
			}
			rank := map[string]int{}
			for i, s := range spec.Grow {
				rank[key+"."+s] = i
			}
			sort.Slice(subs, func(i, j int) bool {
				if rank[subs[i]] != rank[subs[j]] {
					return rank[subs[i]] < rank[subs[j]]
				}
				if len(subs[i]) != len(subs[j]) {
					return len(subs[i]) < len(subs[j]) // image2 before image10
				}
				return subs[i] < subs[j]
			})
			for _, name := range subs {
				f(name, InputSpec{Name: name, Type: "*"})
			}
			continue
		}
		val, ok := inputs[key]
		if !ok {
			continue
		}
		f(key, spec)
		if spec.Type == "COMFY_DYNAMICCOMBO_V3" {
			for _, o := range spec.Dynamic {
				if s, isStr := val.(string); isStr && s == o.Key {
					eachInput(o.Inputs, key+".", inputs, f)
				}
			}
		}
	}
}

// hasSeedControl reports whether the editor adds its "after generating"
// selector to this input. It does so for these two names and on request.
func hasSeedControl(spec InputSpec) bool {
	if spec.Type != "INT" {
		return false
	}
	switch c := spec.Opts[seedControl].(type) {
	case bool:
		return c
	case string:
		return c != ""
	}
	return spec.Name == "seed" || spec.Name == "noise_seed"
}

// ToEditor converts a graph that passed ValidateGraph into the editor's
// format, so the file opens from ComfyUI's workflow sidebar.
func ToEditor(g Graph, nodes map[string]*NodeDef) ([]byte, error) {
	ids := make([]int, 0, len(g))
	for id := range g {
		n, err := strconv.Atoi(id)
		if err != nil {
			return nil, err
		}
		ids = append(ids, n)
	}
	sort.Ints(ids)

	// Column = longest chain of connections leading to the node.
	depth := map[int]int{}
	var depthOf func(id int) int
	depthOf = func(id int) int {
		if d, ok := depth[id]; ok {
			return d
		}
		depth[id] = 0
		d := 0
		for _, val := range g[strconv.Itoa(id)].Inputs {
			if src, _, ok := asLink(val); ok {
				if s, err := strconv.Atoi(src); err == nil {
					d = max(d, depthOf(s)+1)
				}
			}
		}
		depth[id] = d
		return d
	}
	for _, id := range ids {
		depthOf(id)
	}
	sort.SliceStable(ids, func(i, j int) bool { return depth[ids[i]] < depth[ids[j]] })

	wf := edWorkflow{Links: [][6]any{}, Groups: []any{}, Config: map[string]any{}, Extra: map[string]any{}, Version: 0.4}
	byID := map[int]*edNode{}
	nextY := map[int]int{}
	for order, id := range ids {
		src := g[strconv.Itoa(id)]
		def := nodes[src.ClassType]
		n := &edNode{ID: id, Type: src.ClassType, Flags: map[string]any{}, Order: order,
			Inputs: []edInput{}, Outputs: []edOutput{}, Properties: map[string]any{"Node name for S&R": src.ClassType},
			Named: map[string]any{}}
		n.Title, _ = src.Meta["title"].(string)
		for i, typ := range def.Outputs {
			name := typ
			if i < len(def.OutputNames) {
				name = def.OutputNames[i]
			}
			n.Outputs = append(n.Outputs, edOutput{Name: name, Type: typ, Links: []int{}})
		}
		height := 60 + 22*len(def.Outputs)
		eachInput(def.Inputs, "", src.Inputs, func(key string, spec InputSpec) {
			height += 26
			if hasSeedControl(spec) {
				// Left out, the editor would pick "randomize".
				n.Named[seedControl] = "fixed"
				height += 26
			}
			if _, _, linked := asLink(src.Inputs[key]); !linked {
				n.Named[key] = src.Inputs[key]
				if m, _ := spec.Opts["multiline"].(bool); m {
					height += 140
				}
				return
			}
			in := edInput{Name: key, Type: spec.Type}
			if widgetTypes[spec.Type] {
				in.Widget = &edWidget{Name: key}
			}
			n.Inputs = append(n.Inputs, in)
		})
		col := depth[id]
		n.Pos = [2]int{40 + col*420, 40 + nextY[col]}
		n.Size = [2]int{340, height}
		nextY[col] += height + 60
		byID[id] = n
		wf.Nodes = append(wf.Nodes, n)
		wf.LastNodeID = max(wf.LastNodeID, id)
	}
	for _, n := range wf.Nodes {
		for slot := range n.Inputs {
			from, out, _ := asLink(g[strconv.Itoa(n.ID)].Inputs[n.Inputs[slot].Name])
			fromID, err := strconv.Atoi(from)
			if err != nil {
				return nil, err
			}
			wf.LastLinkID++
			link := wf.LastLinkID
			n.Inputs[slot].Link = &link
			o := &byID[fromID].Outputs[out]
			o.Links = append(o.Links, link)
			wf.Links = append(wf.Links, [6]any{link, fromID, out, n.ID, slot, o.Type})
		}
	}
	return json.MarshalIndent(wf, "", "  ")
}

// fromEditor turns an editor-format file back into a graph when nothing
// would be lost: every node is an installed, active type whose values are
// stored by name. Subgraphs, notes, reroutes and muted or bypassed nodes
// make it answer false, and the caller falls back to a summary.
func fromEditor(wf uiWorkflow, nodes map[string]*NodeDef) (Graph, bool) {
	if len(wf.Nodes) == 0 || len(wf.Definitions.Subgraphs) > 0 {
		return nil, false
	}
	type end struct {
		id   string
		slot int
	}
	origin := map[int]end{}
	for _, raw := range wf.Links {
		var a []any
		if json.Unmarshal(raw, &a) != nil || len(a) < 3 {
			return nil, false
		}
		link, ok1 := a[0].(float64)
		id, ok2 := a[1].(float64)
		slot, ok3 := a[2].(float64)
		if !ok1 || !ok2 || !ok3 || id != math.Trunc(id) {
			return nil, false
		}
		origin[int(link)] = end{strconv.Itoa(int(id)), int(slot)}
	}
	g := Graph{}
	for _, n := range wf.Nodes {
		def, ok := nodes[n.Type]
		if !ok || def.APINode || n.Mode != 0 {
			return nil, false
		}
		hasValues := len(n.Widgets) > 0 && string(n.Widgets) != "[]" && string(n.Widgets) != "null"
		if n.Named == nil && hasValues {
			return nil, false
		}
		all := map[string]any{}
		for k, v := range n.Named {
			all[k] = v
		}
		for _, in := range n.Inputs {
			if in.Link == nil {
				continue
			}
			from, ok := origin[*in.Link]
			if !ok {
				return nil, false
			}
			all[in.Name] = []any{from.id, float64(from.slot)}
		}
		node := GraphNode{ClassType: n.Type, Inputs: map[string]any{}}
		// Editor-only widgets (seed control, upload buttons) are not inputs.
		eachInput(def.Inputs, "", all, func(key string, _ InputSpec) { node.Inputs[key] = all[key] })
		if n.Title != "" && n.Title != def.DisplayName {
			node.Meta = map[string]any{"title": n.Title}
		}
		g[string(n.ID)] = node
	}
	return g, true
}
