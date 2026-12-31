package main

import (
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
)

const (
	maxToolOutput = 8000
	maxWorkflow   = 16000 // reading a whole workflow is worth more room
)

// Tools is the complete list of things the model can cause to happen.
// Adding an ability means adding a case here, on purpose.
type Tools struct {
	comfy *Comfy
	hub   *Hub // nil unless model requests were switched on with -publishers

	memorySeen string // memory file as last read or written by this session
	memoryRead bool
}

func fn(name, desc string, props map[string]any, required ...string) map[string]any {
	return map[string]any{
		"type": "function",
		"function": map[string]any{
			"name":        name,
			"description": desc,
			"parameters": map[string]any{
				"type": "object", "properties": props, "required": required,
			},
		},
	}
}

func str(desc string) map[string]any { return map[string]any{"type": "string", "description": desc} }

func (t *Tools) Defs() []map[string]any {
	defs := append(t.workflowDefs(),
		fn("get_memory", "Read all of your memory: notes kept between conversations. It is already shown to you when a conversation starts.", map[string]any{}),
		fn("save_memory", fmt.Sprintf("Replace all of your memory with new text. Send the complete text, including everything worth keeping. Maximum %d characters; a longer text is refused.", maxMemoryChars),
			map[string]any{"content": str("The whole new memory, as short plain lines")}, "content"),
	)
	if t.hub != nil {
		defs = append(defs,
			fn("list_repo_files", "List the model files (.safetensors and .gguf, with sizes) in a Hugging Face repository from an allowed publisher. This does not download anything.",
				map[string]any{"repo": str("publisher/name, for example Comfy-Org/gemma-4")}, "repo"),
			fn("read_model_page", "Read the description page of a Hugging Face repository from an allowed publisher: recommended settings, which files go together, licence. Reference text written by others.",
				map[string]any{"repo": str("publisher/name")}, "repo"),
			fn("request_model", "File a request for the user to fetch one model file. Nothing is downloaded: the user reviews the request and arranges it.",
				map[string]any{
					"repo":   str("publisher/name"),
					"file":   str("File path exactly as list_repo_files showed it"),
					"folder": str("ComfyUI model folder the file belongs in, for example diffusion_models, loras, vae, text_encoders"),
					"reason": str("One sentence for the user: what the file is and why it is needed"),
				}, "repo", "file", "folder", "reason"),
			fn("list_model_requests", "Show the model requests on file: which are waiting, and which files have been installed, in which folder and under what name.", map[string]any{}),
		)
	}
	return defs
}

func (t *Tools) workflowDefs() []map[string]any {
	return []map[string]any{
		fn("search_nodes", "Find ComfyUI node types by keyword. Matches the name, title, category and description. Returns up to 40 matches. With output_type, only node types that produce that connection type, those that create it from nothing first; query may then be empty. With neither, lists the categories.",
			map[string]any{
				"query":       str("One or more words, for example: load image, ksampler, ltx, save video"),
				"output_type": str("Optional connection type as node_info shows it, for example MODEL, MASK, IMAGE, CLIP. Use it to find what can feed an input."),
			}, "query"),
		fn("node_info", "Show one node type: its inputs (name, type, default, range, allowed choices) and its outputs with their index numbers. Call this before using a node type in a workflow.",
			map[string]any{"name": str("Exact node type name as search_nodes returned it, for example KSampler")}, "name"),
		fn("list_workflows", "List the saved workflows, as paths relative to the workflows folder.", map[string]any{}),
		fn("read_workflow", "Read one saved workflow as a summary of its nodes, values and connections.",
			map[string]any{"path": str("A path from list_workflows, for example: agent/my flow.json")}, "path"),
		fn("search_templates", "Search ComfyUI's built-in library of official example workflows, by model name or task. Only examples that run locally are listed. With an empty query, lists the categories.",
			map[string]any{"query": str("One or more words, for example: qwen image 2.1, ltx image to video, controlnet")}, "query"),
		fn("read_template", "Read one built-in example: the model files it needs, whether each is installed, and its nodes, values and connections.",
			map[string]any{"name": str("Exact template name from search_templates")}, "name"),
		fn("save_workflow", "Check a workflow and, if it has no errors, save it as workflows/agent/<name>.json. Returns the list of errors to fix otherwise. Saving again under the same name replaces the earlier file.",
			map[string]any{
				"name":     str("File name without extension: letters, digits, spaces, _ and - only"),
				"workflow": map[string]any{"type": "object", "description": `The workflow in ComfyUI API format: {"1": {"class_type": "NodeType", "inputs": {"literal": 5, "connection": ["2", 0]}}, "2": {...}}`},
			}, "name", "workflow"),
	}
}

// Call runs one tool and always returns text for the model, errors included.
func (t *Tools) Call(name, rawArgs string) string {
	var args map[string]json.RawMessage
	if rawArgs != "" {
		if err := json.Unmarshal([]byte(rawArgs), &args); err != nil {
			return "Error: the arguments were not valid JSON: " + err.Error()
		}
	}
	text := func(key string) string {
		var s string
		_ = json.Unmarshal(args[key], &s)
		return strings.TrimSpace(s)
	}
	var out string
	switch name {
	case "search_nodes":
		out = t.searchNodes(text("query"), text("output_type"))
	case "node_info":
		out = t.nodeInfo(text("name"))
	case "list_workflows":
		paths, err := t.comfy.ListWorkflows()
		if err != nil {
			return "Error: " + err.Error()
		}
		if len(paths) == 0 {
			return "No saved workflows."
		}
		out = strings.Join(paths, "\n")
	case "read_workflow":
		body, err := t.comfy.ReadWorkflow(text("path"))
		if err != nil {
			return "Error: " + err.Error()
		}
		out = SummarizeWorkflow(body, t.comfy.nodes)
	case "search_templates":
		out = t.searchTemplates(text("query"))
	case "read_template":
		out = t.readTemplate(text("name"))
	case "save_workflow":
		return t.saveWorkflow(text("name"), args["workflow"])
	case "get_memory":
		return t.getMemory()
	case "save_memory":
		if _, ok := args["content"]; !ok {
			return "Error: content is missing."
		}
		return t.saveMemory(text("content"))
	case "list_repo_files", "read_model_page", "request_model", "list_model_requests":
		if t.hub == nil {
			return "Error: model requests are not switched on."
		}
		switch name {
		case "list_repo_files":
			out = t.listRepoFiles(text("repo"))
		case "read_model_page":
			return t.readModelPage(text("repo"))
		case "request_model":
			return t.requestModel(text("repo"), text("file"), text("folder"), text("reason"))
		default:
			out = t.listModelRequests()
		}
	default:
		return fmt.Sprintf("Error: there is no tool named %q.", name)
	}
	limit := maxToolOutput
	if name == "read_workflow" || name == "read_template" {
		limit = maxWorkflow
	}
	if len(out) > limit {
		out = out[:limit] + "\n[cut off here: the result was too long]"
	}
	return out
}

func (t *Tools) searchNodes(query, outputType string) string {
	words := strings.Fields(strings.ToLower(query))
	outputType = strings.ToUpper(outputType)
	if len(words) == 0 && outputType == "" {
		counts := map[string]int{}
		for _, d := range t.comfy.nodes {
			if !d.APINode && !d.Deprecated {
				counts[d.Category]++
			}
		}
		cats := make([]string, 0, len(counts))
		for c, n := range counts {
			cats = append(cats, fmt.Sprintf("%s (%d)", c, n))
		}
		sort.Strings(cats)
		return "Categories:\n" + strings.Join(cats, "\n")
	}
	type hit struct {
		score int
		line  string
	}
	var hits []hit
	for _, d := range t.comfy.nodes {
		if d.APINode || d.Deprecated {
			continue
		}
		head := strings.ToLower(d.Name + " " + d.DisplayName)
		all := head + " " + strings.ToLower(d.Category+" "+strings.Join(d.Aliases, " ")+" "+d.Description)
		score := 0
		if outputType != "" {
			if !slices.Contains(d.Outputs, outputType) {
				continue
			}
			score = 100 // a node that also takes this type only passes it on
			if slices.ContainsFunc(d.Inputs, func(in InputSpec) bool { return in.Type == outputType }) {
				score = 1
			}
		}
		for _, w := range words {
			switch {
			case strings.Contains(head, w):
				score += 2
			case strings.Contains(all, w):
				score++
			default:
				score = -1 << 20
			}
		}
		if score > 0 {
			hits = append(hits, hit{score, fmt.Sprintf("%s — %s [%s]", d.Name, d.DisplayName, d.Category)})
		}
	}
	if len(hits) == 0 && outputType != "" {
		return fmt.Sprintf("No installed node type produces %s and matches those words. Try output_type alone, with an empty query.", outputType)
	}
	if len(hits) == 0 {
		return "No installed node type matches all of those words. Try fewer words, search_templates for the task, or output_type to find what can feed an input. A node type that appears in a saved workflow but cannot be found here is not installed: tell the user instead of searching again."
	}
	sort.Slice(hits, func(i, j int) bool {
		if hits[i].score != hits[j].score {
			return hits[i].score > hits[j].score
		}
		return hits[i].line < hits[j].line
	})
	total := len(hits)
	if total > 40 {
		hits = hits[:40]
	}
	lines := make([]string, len(hits))
	for i, h := range hits {
		lines[i] = h.line
	}
	out := strings.Join(lines, "\n")
	if total > 40 {
		out += fmt.Sprintf("\n(%d matches; showing 40. Add a word to narrow it.)", total)
	}
	return out
}

func (t *Tools) nodeInfo(name string) string {
	d, ok := t.comfy.nodes[name]
	if !ok {
		return fmt.Sprintf("There is no node type named %q. Names are case-sensitive; use search_nodes.", name)
	}
	if d.APINode {
		return fmt.Sprintf("%q sends data to an outside service and is not available here.", name)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s — %s [%s]\n", d.Name, d.DisplayName, d.Category)
	if d.Description != "" {
		b.WriteString(truncate(d.Description, 400) + "\n")
	}
	if d.OutputNode {
		b.WriteString("This is an output node.\n")
	}
	b.WriteString("Inputs:\n")
	writeSpecs(&b, d.Inputs, "", "  ", 0)
	b.WriteString("Outputs (index: name, type):\n")
	if len(d.Outputs) == 0 {
		b.WriteString("  none\n")
	}
	for i, typ := range d.Outputs {
		n := typ
		if i < len(d.OutputNames) {
			n = d.OutputNames[i]
		}
		fmt.Fprintf(&b, "  %d: %s, %s\n", i, n, typ)
	}
	return b.String()
}

func writeSpecs(b *strings.Builder, specs []InputSpec, prefix, indent string, depth int) {
	if len(specs) == 0 {
		b.WriteString(indent + "none\n")
	}
	for _, s := range specs {
		need := "optional"
		if s.Required {
			need = "required"
		}
		key := prefix + s.Name
		switch {
		case s.Type == "COMFY_DYNAMICCOMBO_V3":
			keys := make([]string, len(s.Dynamic))
			for i, o := range s.Dynamic {
				keys[i] = o.Key
			}
			fmt.Fprintf(b, "%s%s (%s): one of %s\n", indent, key, need, jsonList(keys))
			if depth < 2 {
				for _, o := range s.Dynamic {
					if len(o.Inputs) > 0 {
						fmt.Fprintf(b, "%s  when %q, these extra inputs exist (may be left out):\n", indent, o.Key)
						writeSpecs(b, o.Inputs, key+".", indent+"    ", depth+1)
					}
				}
			}
		case s.Type == "COMFY_AUTOGROW_V3":
			if len(s.Grow) > 0 {
				fmt.Fprintf(b, "%s%s (%s): a growing list of connections, written as inputs %q, %q, … up to %q\n",
					indent, key, need, key+"."+s.Grow[0], key+"."+s.Grow[min(1, len(s.Grow)-1)], key+"."+s.Grow[len(s.Grow)-1])
			} else {
				fmt.Fprintf(b, "%s%s (%s): a growing list of connections, written as inputs %q, …\n", indent, key, need, key+".<name>")
			}
		case s.Type == "COMBO":
			fmt.Fprintf(b, "%s%s (%s, choice)%s: %s\n", indent, key, need, optsText(s), choicesText(s.Choices))
		case widgetTypes[s.Type]:
			fmt.Fprintf(b, "%s%s (%s, %s)%s\n", indent, key, need, s.Type, optsText(s))
		default:
			fmt.Fprintf(b, "%s%s (%s, connection of type %s)\n", indent, key, need, s.Type)
		}
	}
}

func optsText(s InputSpec) string {
	var parts []string
	for _, k := range []string{"default", "min", "max"} {
		if v, ok := s.Opts[k]; ok {
			if f, isNum := v.(float64); isNum && (f > 1e15 || f < -1e15) {
				continue // a limit this large tells the model nothing
			}
			j, _ := json.Marshal(v)
			parts = append(parts, k+" "+truncate(string(j), 120))
		}
	}
	if m, _ := s.Opts["multiline"].(bool); m {
		parts = append(parts, "multiline text")
	}
	if len(parts) == 0 {
		return ""
	}
	return " " + strings.Join(parts, ", ")
}

func choicesText(choices []any) string {
	if len(choices) == 0 {
		return "no choices available (nothing installed)"
	}
	const show = 60
	n := min(len(choices), show)
	parts := make([]string, n)
	for i := 0; i < n; i++ {
		j, _ := json.Marshal(choices[i])
		parts[i] = string(j)
	}
	out := strings.Join(parts, ", ")
	if len(choices) > show {
		out += fmt.Sprintf(" … (%d in all)", len(choices))
	}
	return out
}

func jsonList(items []string) string {
	parts := make([]string, len(items))
	for i, s := range items {
		j, _ := json.Marshal(s)
		parts[i] = string(j)
	}
	return strings.Join(parts, ", ")
}

func (t *Tools) saveWorkflow(name string, raw json.RawMessage) string {
	if !validName(name) {
		return "Error: the name may contain only letters, digits, spaces, _ and -, must start with a letter or digit, and be at most 63 characters."
	}
	// Some models send the workflow as a JSON string instead of an object.
	var asText string
	if json.Unmarshal(raw, &asText) == nil {
		raw = json.RawMessage(asText)
	}
	var g Graph
	if err := json.Unmarshal(raw, &g); err != nil {
		return `Error: the workflow is not in API format. It must be an object like {"1": {"class_type": "…", "inputs": {…}}}. ` + err.Error()
	}
	if errs := ValidateGraph(g, t.comfy.nodes); len(errs) > 0 {
		return fmt.Sprintf("Not saved. %d problem(s) to fix:\n- %s", len(errs), strings.Join(errs, "\n- "))
	}
	content, err := ToEditor(g, t.comfy.nodes)
	if err != nil {
		return "Error: " + err.Error()
	}
	path, err := t.comfy.SaveAgentWorkflow(name, content)
	if err != nil {
		return "Error: " + err.Error()
	}
	return fmt.Sprintf("Saved %s (%d nodes). It has not been run.", path, len(g))
}
