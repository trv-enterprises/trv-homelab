package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
)

// newHTTPClient returns a client that ignores proxy settings and refuses
// redirects, so a server cannot send this program to a third address.
func newHTTPClient(timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout:   timeout,
		Transport: &http.Transport{Proxy: nil},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// Comfy is the whole of this program's access to ComfyUI: read the node
// catalog, list and read saved workflows, and write a file under
// workflows/agent/. It has no method that queues a run.
type Comfy struct {
	base  string
	hc    *http.Client
	nodes map[string]*NodeDef
	tpls  []template // read once: the library changes only with ComfyUI itself
}

// InputSpec is one input of a node type, as /object_info describes it.
type InputSpec struct {
	Name     string
	Type     string // "COMBO" when the catalog gives a list of choices
	Required bool
	Choices  []any
	Opts     map[string]any
	Dynamic  []DynOption // COMFY_DYNAMICCOMBO_V3: sub-inputs depend on the chosen key
	Grow     []string    // COMFY_AUTOGROW_V3: allowed sub-input names
}

type DynOption struct {
	Key    string
	Inputs []InputSpec
}

type NodeDef struct {
	Name        string
	DisplayName string
	Description string
	Category    string
	APINode     bool
	Deprecated  bool
	OutputNode  bool
	Aliases     []string
	Inputs      []InputSpec
	Outputs     []string
	OutputNames []string
}

type rawNodeDef struct {
	Input       map[string]map[string]json.RawMessage `json:"input"`
	InputOrder  map[string][]string                   `json:"input_order"`
	Output      []json.RawMessage                     `json:"output"`
	OutputName  []string                              `json:"output_name"`
	DisplayName string                                `json:"display_name"`
	Description string                                `json:"description"`
	Category    string                                `json:"category"`
	APINode     bool                                  `json:"api_node"`
	Deprecated  bool                                  `json:"deprecated"`
	OutputNode  bool                                  `json:"output_node"`
	Aliases     []string                              `json:"search_aliases"`
}

func (c *Comfy) get(path string, limit int64) ([]byte, error) {
	resp, err := c.hc.Get(c.base + path)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusNotFound {
		return nil, fmt.Errorf("%w: ComfyUI answered %s for %s", errNotFound, resp.Status, path)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("ComfyUI answered %s for %s", resp.Status, path)
	}
	return body, nil
}

var errNotFound = errors.New("not found")

// LoadCatalog reads every node type ComfyUI offers.
func (c *Comfy) LoadCatalog() error {
	body, err := c.get("/object_info", 64<<20)
	if err != nil {
		return err
	}
	nodes, err := parseCatalog(body)
	if err != nil {
		return err
	}
	c.nodes = nodes
	return nil
}

func parseCatalog(body []byte) (map[string]*NodeDef, error) {
	var raw map[string]rawNodeDef
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, fmt.Errorf("node catalog: %w", err)
	}
	nodes := make(map[string]*NodeDef, len(raw))
	for name, r := range raw {
		d := &NodeDef{
			Name: name, DisplayName: r.DisplayName, Description: r.Description,
			Category: r.Category, APINode: r.APINode, Deprecated: r.Deprecated,
			OutputNode: r.OutputNode, Aliases: r.Aliases, OutputNames: r.OutputName,
		}
		for _, o := range r.Output {
			var s string
			if json.Unmarshal(o, &s) != nil {
				s = "COMBO" // an output given as a list of choices
			}
			d.Outputs = append(d.Outputs, s)
		}
		d.Inputs = parseSection(r.Input, r.InputOrder)
		nodes[name] = d
	}
	return nodes, nil
}

func parseSection(input map[string]map[string]json.RawMessage, order map[string][]string) []InputSpec {
	var out []InputSpec
	for _, sec := range []string{"required", "optional"} {
		names := order[sec]
		if len(names) == 0 {
			for n := range input[sec] {
				names = append(names, n)
			}
			sort.Strings(names)
		}
		for _, n := range names {
			raw, ok := input[sec][n]
			if !ok {
				continue
			}
			spec := parseSpec(raw)
			spec.Name = n
			spec.Required = sec == "required"
			out = append(out, spec)
		}
	}
	return out
}

func parseSpec(raw json.RawMessage) InputSpec {
	var parts []json.RawMessage
	spec := InputSpec{Type: "UNKNOWN"}
	if json.Unmarshal(raw, &parts) != nil || len(parts) == 0 {
		return spec
	}
	if len(parts) > 1 {
		_ = json.Unmarshal(parts[1], &spec.Opts)
	}
	var typ string
	if json.Unmarshal(parts[0], &typ) == nil {
		spec.Type = typ
	} else {
		spec.Type = "COMBO"
		_ = json.Unmarshal(parts[0], &spec.Choices)
	}
	if len(parts) < 2 {
		return spec
	}
	switch spec.Type {
	case "COMBO":
		if spec.Choices == nil {
			spec.Choices, _ = spec.Opts["options"].([]any)
		}
	case "COMFY_DYNAMICCOMBO_V3":
		var o struct {
			Options []struct {
				Key    any                                   `json:"key"`
				Inputs map[string]map[string]json.RawMessage `json:"inputs"`
			} `json:"options"`
		}
		_ = json.Unmarshal(parts[1], &o)
		for _, opt := range o.Options {
			spec.Dynamic = append(spec.Dynamic, DynOption{
				Key:    fmt.Sprint(opt.Key),
				Inputs: parseSection(opt.Inputs, nil),
			})
		}
	case "COMFY_AUTOGROW_V3":
		var o struct {
			Template struct {
				Names []string `json:"names"`
			} `json:"template"`
		}
		_ = json.Unmarshal(parts[1], &o)
		spec.Grow = o.Template.Names
	}
	return spec
}

// ListWorkflows returns the saved workflow paths, relative to workflows/.
func (c *Comfy) ListWorkflows() ([]string, error) {
	body, err := c.get("/userdata?dir=workflows&recurse=true&split=false", 4<<20)
	if errors.Is(err, errNotFound) {
		return nil, nil // a new ComfyUI has no workflows folder until the first save
	}
	if err != nil {
		return nil, err
	}
	var paths []string
	if err := json.Unmarshal(body, &paths); err != nil {
		return nil, err
	}
	sort.Strings(paths)
	return paths, nil
}

func userdataPath(rel string) string {
	return "/userdata/" + url.PathEscape("workflows/"+rel)
}

// ReadWorkflow fetches one saved workflow. rel is relative to workflows/.
func (c *Comfy) ReadWorkflow(rel string) ([]byte, error) {
	rel = strings.ReplaceAll(rel, "\\", "/")
	rel = strings.TrimPrefix(rel, "workflows/")
	if rel == "" || strings.HasPrefix(rel, "/") || !strings.HasSuffix(rel, ".json") {
		return nil, errors.New("path must be a .json file under workflows/")
	}
	for _, part := range strings.Split(rel, "/") {
		if part == ".." || part == "." || part == "" {
			return nil, errors.New("path must stay inside workflows/")
		}
	}
	return c.get(userdataPath(rel), 16<<20)
}

// SaveAgentWorkflow writes workflows/agent/<name>.json and nothing else.
// The caller has already checked name with validName.
func (c *Comfy) SaveAgentWorkflow(name string, content []byte) (string, error) {
	if !validName(name) {
		return "", errors.New("invalid workflow name")
	}
	rel := "agent/" + name + ".json"
	req, err := http.NewRequest(http.MethodPost, c.base+userdataPath(rel)+"?overwrite=true", bytes.NewReader(content))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.hc.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("ComfyUI answered %s when saving", resp.Status)
	}
	return "workflows/" + rel, nil
}
