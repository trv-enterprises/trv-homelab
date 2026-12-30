package main

import (
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// GraphNode is one node of a workflow in ComfyUI's API format: the keys of
// the graph are node ids, a literal input is a plain value, and a connection
// is [source node id, output index].
type GraphNode struct {
	ClassType string         `json:"class_type"`
	Inputs    map[string]any `json:"inputs"`
	Meta      map[string]any `json:"_meta,omitempty"`
}

type Graph map[string]GraphNode

const (
	maxGraphNodes = 200
	maxErrors     = 20
)

var nameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 _-]{0,62}$`)

// validName limits a saved file's name to characters that cannot form a path.
func validName(name string) bool {
	return nameRE.MatchString(name) && strings.TrimSpace(name) == name
}

var widgetTypes = map[string]bool{"INT": true, "FLOAT": true, "STRING": true, "BOOLEAN": true, "COMBO": true}

type validator struct {
	g     Graph
	nodes map[string]*NodeDef
	errs  []string
}

func (v *validator) errf(format string, a ...any) {
	if len(v.errs) < maxErrors {
		v.errs = append(v.errs, fmt.Sprintf(format, a...))
	}
}

// ValidateGraph checks a graph against the node catalog and returns every
// problem found, worded so the model can correct it. An empty result means
// the graph uses only known local node types, with inputs ComfyUI accepts.
func ValidateGraph(g Graph, nodes map[string]*NodeDef) []string {
	v := &validator{g: g, nodes: nodes}
	if len(g) == 0 {
		return []string{"the workflow has no nodes"}
	}
	if len(g) > maxGraphNodes {
		return []string{fmt.Sprintf("the workflow has %d nodes; the limit is %d", len(g), maxGraphNodes)}
	}
	ids := make([]string, 0, len(g))
	for id := range g {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool {
		a, _ := strconv.Atoi(ids[i])
		b, _ := strconv.Atoi(ids[j])
		return a < b
	})
	hasOutput := false
	for _, id := range ids {
		if n, err := strconv.Atoi(id); err != nil || n < 1 || strconv.Itoa(n) != id {
			v.errf("node id %q: ids must be positive whole numbers written as strings, like \"1\"", id)
			continue
		}
		node := g[id]
		def, ok := nodes[node.ClassType]
		switch {
		case !ok:
			v.errf("node %s: unknown class_type %q (find real names with search_nodes)", id, node.ClassType)
			continue
		case def.APINode:
			v.errf("node %s: %q sends data to an outside service and is not allowed here", id, node.ClassType)
			continue
		}
		if def.OutputNode {
			hasOutput = true
		}
		used := map[string]bool{}
		v.checkInputs(id, def.Inputs, "", node.Inputs, used, true)
		var unknown []string
		for name := range node.Inputs {
			if !used[name] {
				unknown = append(unknown, name)
			}
		}
		if len(unknown) > 0 {
			sort.Strings(unknown)
			v.errf("node %s (%s): unknown input(s) %s; its inputs are: %s", id, node.ClassType,
				strings.Join(unknown, ", "), strings.Join(inputNames(def.Inputs), ", "))
		}
	}
	if len(v.errs) == 0 {
		if !hasOutput {
			v.errf("the workflow has no output node (for example a save or preview node), so running it would produce nothing")
		}
		if cyc := findCycle(g); cyc != "" {
			v.errf("the connections form a loop through node %s", cyc)
		}
	}
	return v.errs
}

func inputNames(specs []InputSpec) []string {
	names := make([]string, 0, len(specs))
	for _, s := range specs {
		names = append(names, s.Name)
	}
	return names
}

func (v *validator) checkInputs(id string, specs []InputSpec, prefix string, inputs map[string]any, used map[string]bool, strict bool) {
	class := v.g[id].ClassType
	for _, spec := range specs {
		key := prefix + spec.Name
		if spec.Type == "COMFY_AUTOGROW_V3" {
			for name, val := range inputs {
				sub, ok := strings.CutPrefix(name, key+".")
				if !ok {
					continue
				}
				used[name] = true
				if len(spec.Grow) > 0 && !contains(spec.Grow, sub) {
					v.errf("node %s (%s): %q is not a slot of %s; slots are %s.%s … %s.%s", id, class, name, key,
						key, spec.Grow[0], key, spec.Grow[len(spec.Grow)-1])
				}
				if src, slot, ok := asLink(val); ok {
					v.checkLink(id, name, src, slot, "*")
				}
			}
			continue
		}
		val, present := inputs[key]
		if !present {
			if spec.Required && strict {
				v.errf("node %s (%s): required input %q is missing%s", id, class, key, defaultHint(spec))
			}
			continue
		}
		used[key] = true
		if spec.Type == "COMFY_DYNAMICCOMBO_V3" {
			chosen := fmt.Sprint(val)
			var opt *DynOption
			keys := make([]string, 0, len(spec.Dynamic))
			for i := range spec.Dynamic {
				keys = append(keys, spec.Dynamic[i].Key)
				if spec.Dynamic[i].Key == chosen {
					opt = &spec.Dynamic[i]
				}
			}
			if opt == nil {
				v.errf("node %s (%s): input %q is %q; allowed values: %s", id, class, key, chosen, strings.Join(keys, ", "))
				continue
			}
			// Sub-inputs are written "<input>.<name>". They are checked when
			// given but not demanded, because ComfyUI fills their defaults.
			v.checkInputs(id, opt.Inputs, key+".", inputs, used, false)
			continue
		}
		if src, slot, ok := asLink(val); ok {
			v.checkLink(id, key, src, slot, spec.Type)
			continue
		}
		v.checkLiteral(id, key, spec, val)
	}
}

func defaultHint(spec InputSpec) string {
	if d, ok := spec.Opts["default"]; ok {
		b, _ := json.Marshal(d)
		return " (its default is " + string(b) + ")"
	}
	if !widgetTypes[spec.Type] {
		return " (connect it as [\"<node id>\", <output index>] from a node with a " + spec.Type + " output)"
	}
	return ""
}

// asLink reports whether val is a connection: [node id, output index].
func asLink(val any) (src string, slot int, ok bool) {
	arr, isArr := val.([]any)
	if !isArr || len(arr) != 2 {
		return "", 0, false
	}
	f, isNum := arr[1].(float64)
	if !isNum || f != math.Trunc(f) || f < 0 {
		return "", 0, false
	}
	switch s := arr[0].(type) {
	case string:
		return s, int(f), true
	case float64:
		return strconv.FormatFloat(s, 'f', -1, 64), int(f), true
	}
	return "", 0, false
}

func (v *validator) checkLink(id, key, src string, slot int, want string) {
	class := v.g[id].ClassType
	from, ok := v.g[src]
	if !ok {
		v.errf("node %s (%s): input %q connects to node %q, which does not exist", id, class, key, src)
		return
	}
	def, ok := v.nodes[from.ClassType]
	if !ok {
		return // reported where that node is checked
	}
	if slot >= len(def.Outputs) {
		v.errf("node %s (%s): input %q uses output %d of node %s (%s), which has %d output(s): %s",
			id, class, key, slot, src, from.ClassType, len(def.Outputs), describeOutputs(def))
		return
	}
	if got := def.Outputs[slot]; !typesMatch(got, want) {
		v.errf("node %s (%s): input %q needs %s, but output %d of node %s (%s) is %s; its outputs are: %s",
			id, class, key, want, slot, src, from.ClassType, got, describeOutputs(def))
	}
}

func describeOutputs(def *NodeDef) string {
	if len(def.Outputs) == 0 {
		return "none"
	}
	parts := make([]string, len(def.Outputs))
	for i, t := range def.Outputs {
		parts[i] = fmt.Sprintf("%d=%s", i, t)
	}
	return strings.Join(parts, ", ")
}

// typesMatch follows ComfyUI's own rule: "*" matches anything and a
// comma-separated type matches when the two sets share a member. Types of
// the newer dynamic kind are resolved by ComfyUI at run time and pass here.
func typesMatch(got, want string) bool {
	if got == want || got == "*" || want == "*" ||
		strings.HasPrefix(got, "COMFY_") || strings.HasPrefix(want, "COMFY_") {
		return true
	}
	for _, g := range strings.Split(got, ",") {
		for _, w := range strings.Split(want, ",") {
			if g == w {
				return true
			}
		}
	}
	return false
}

func (v *validator) checkLiteral(id, key string, spec InputSpec, val any) {
	class := v.g[id].ClassType
	bad := func(what string) {
		b, _ := json.Marshal(val)
		v.errf("node %s (%s): input %q must be %s, got %s", id, class, key, what, truncate(string(b), 80))
	}
	switch spec.Type {
	case "INT", "FLOAT":
		f, ok := val.(float64)
		if !ok {
			bad("a number")
			return
		}
		if spec.Type == "INT" && f != math.Trunc(f) {
			bad("a whole number")
			return
		}
		if lo, ok := spec.Opts["min"].(float64); ok && f < lo {
			bad(fmt.Sprintf("at least %v", lo))
		}
		if hi, ok := spec.Opts["max"].(float64); ok && f > hi {
			bad(fmt.Sprintf("at most %v", hi))
		}
	case "STRING":
		if _, ok := val.(string); !ok {
			bad("a string")
		}
	case "BOOLEAN":
		if _, ok := val.(bool); !ok {
			bad("true or false")
		}
	case "COMBO":
		if len(spec.Choices) == 0 {
			v.errf("node %s (%s): input %q has no choices available (no matching file is installed)", id, class, key)
			return
		}
		want, _ := json.Marshal(val)
		for _, c := range spec.Choices {
			if b, _ := json.Marshal(c); string(b) == string(want) {
				return
			}
		}
		bad("one of the choices node_info lists for it, copied exactly")
	default:
		// These take any type, but only as a connection: the editor gives
		// them no field, so a plain value would be lost when the file opens.
		if spec.Type == "*" || spec.Type == "COMFY_MATCHTYPE_V3" {
			bad("a connection [\"<node id>\", <output index>]; put the value in a primitive node (search_nodes: primitive) and connect that")
			return
		}
		if !strings.HasPrefix(spec.Type, "COMFY_") {
			bad(fmt.Sprintf("a connection [\"<node id>\", <output index>] from a node with a %s output", spec.Type))
		}
	}
}

func findCycle(g Graph) string {
	const (
		visiting = 1
		done     = 2
	)
	state := map[string]int{}
	var visit func(id string) string
	visit = func(id string) string {
		switch state[id] {
		case visiting:
			return id
		case done:
			return ""
		}
		state[id] = visiting
		for _, val := range g[id].Inputs {
			if src, _, ok := asLink(val); ok {
				if _, exists := g[src]; exists {
					if c := visit(src); c != "" {
						return c
					}
				}
			}
		}
		state[id] = done
		return ""
	}
	ids := make([]string, 0, len(g))
	for id := range g {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		if c := visit(id); c != "" {
			return c
		}
	}
	return ""
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}
