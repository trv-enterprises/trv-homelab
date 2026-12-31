package main

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// The template library is the set of example workflows that ComfyUI itself
// ships and serves. Reading it goes to ComfyUI only, never to the web.

type template struct {
	Name        string   `json:"name"`
	Title       string   `json:"title"`
	Description string   `json:"description"`
	Tags        []string `json:"tags"`
	Models      []string `json:"models"`
	Date        string   `json:"date"`
	Usage       int      `json:"usage"`
	// false marks a template that runs on a paid online service. Local
	// ones carry true, or nothing for the older entries.
	OpenSource *bool `json:"openSource"`
	category   string
}

// Templates lists the library without the entries that need a paid service.
func (c *Comfy) Templates() ([]template, error) {
	if c.tpls != nil {
		return c.tpls, nil
	}
	body, err := c.get("/templates/index.json", 16<<20)
	if err != nil {
		return nil, err
	}
	var groups []struct {
		Title     string     `json:"title"`
		Templates []template `json:"templates"`
	}
	if err := json.Unmarshal(body, &groups); err != nil {
		return nil, fmt.Errorf("template list: %w", err)
	}
	var out []template
	for _, g := range groups {
		for _, t := range g.Templates {
			if (t.OpenSource != nil && !*t.OpenSource) || !partRE.MatchString(t.Name) {
				continue
			}
			t.category = g.Title
			out = append(out, t)
		}
	}
	c.tpls = out
	return out, nil
}

func (t *Tools) searchTemplates(query string) string {
	all, err := t.comfy.Templates()
	if err != nil {
		return "Error: " + err.Error()
	}
	words := strings.Fields(plain(query))
	if len(words) == 0 {
		counts := map[string]int{}
		for _, x := range all {
			counts[x.category]++
		}
		var lines []string
		for c, n := range counts {
			lines = append(lines, fmt.Sprintf("%s (%d)", c, n))
		}
		sort.Strings(lines)
		return "Template categories:\n" + strings.Join(lines, "\n")
	}
	type hit struct {
		score int
		tpl   template
	}
	var hits, near []hit // near: some of the words, scored by how many
	for _, x := range all {
		head := plain(x.Name + " " + x.Title + " " + strings.Join(x.Models, " "))
		rest := plain(x.category + " " + strings.Join(x.Tags, " ") + " " + x.Description)
		score, found := 0, 0
		for _, w := range words {
			switch {
			case strings.Contains(head, w):
				score, found = score+2, found+1
			case strings.Contains(rest, w):
				score, found = score+1, found+1
			}
		}
		switch {
		case found == len(words):
			hits = append(hits, hit{score, x})
		case found*2 >= len(words) && found > 0:
			near = append(near, hit{found*100 + score, x})
		}
	}
	intro := ""
	if len(hits) == 0 && len(near) > 0 {
		hits, intro = near, "(No template has all of those words. These have some of them, best match first.)\n"
	}
	if len(hits) == 0 {
		return "No template matches all of those words. Try fewer words, for example only the model's name."
	}
	sort.SliceStable(hits, func(i, j int) bool {
		if hits[i].score != hits[j].score {
			return hits[i].score > hits[j].score
		}
		return hits[i].tpl.Date > hits[j].tpl.Date // newest first
	})
	const show = 20
	var b strings.Builder
	b.WriteString(intro)
	for i, h := range hits {
		if i == show {
			fmt.Fprintf(&b, "(%d matches; showing %d. Add a word to narrow it.)\n", len(hits), show)
			break
		}
		fmt.Fprintf(&b, "%s — %s [%s, %s]: %s\n", h.tpl.Name, h.tpl.Title, h.tpl.category, h.tpl.Date, truncate(h.tpl.Description, 160))
	}
	return b.String()
}

// templatesFor adds matching templates to the first node search of a request.
// The model is told to look at the templates first, and does not reliably do
// it, so the program puts them in front of it.
func (t *Tools) templatesFor(rawArgs string) string {
	var in struct {
		Query string `json:"query"`
	}
	if json.Unmarshal([]byte(rawArgs), &in) != nil || strings.TrimSpace(in.Query) == "" {
		return ""
	}
	found := t.searchTemplates(in.Query)
	if strings.HasPrefix(found, "No ") || strings.HasPrefix(found, "Error") {
		return ""
	}
	lines := strings.Split(strings.TrimSpace(found), "\n")
	return "\n\nOfficial templates for the same words. If one does this task, read it with read_template before searching for more nodes:\n" + strings.Join(lines[:min(len(lines), 7)], "\n")
}

// plain lowers text and turns separators into spaces, so "qwen-image 2.1"
// finds "image_qwen_image_2_1_t2i".
func plain(s string) string {
	return strings.Map(func(r rune) rune {
		switch r {
		case '_', '-', '.', ':', ',', '/':
			return ' '
		}
		return r
	}, strings.ToLower(s))
}

func (t *Tools) readTemplate(name string) string {
	all, err := t.comfy.Templates()
	if err != nil {
		return "Error: " + err.Error()
	}
	var tpl *template
	for i := range all {
		if all[i].Name == name {
			tpl = &all[i]
		}
	}
	if tpl == nil {
		return fmt.Sprintf("Error: there is no template named %q that runs locally. Use search_templates and copy a name exactly.", name)
	}
	body, err := t.comfy.get("/templates/"+tpl.Name+".json", 16<<20)
	if err != nil {
		return "Error: " + err.Error()
	}
	var wf struct {
		tplGraph
		Definitions struct {
			Subgraphs []tplGraph `json:"subgraphs"`
		} `json:"definitions"`
	}
	if err := json.Unmarshal(body, &wf); err != nil {
		return "Error: this template could not be read."
	}
	// The list's own flag is checked against what the template contains.
	var files []string
	seen := map[string]bool{}
	lacking := map[string]bool{} // folders with at least one missing file
	installed := map[string][]string{}
	for _, g := range append([]tplGraph{wf.tplGraph}, wf.Definitions.Subgraphs...) {
		for _, n := range g.Nodes {
			if def, ok := t.comfy.nodes[n.Type]; ok && def.APINode {
				return fmt.Sprintf("Error: template %q uses %s, which needs a paid online service.", name, n.Type)
			}
			for _, m := range n.Properties.Models {
				key := m.Directory + "/" + m.Name
				if seen[key] || !partRE.MatchString(m.Directory) {
					continue
				}
				seen[key] = true
				if _, done := installed[m.Directory]; !done {
					var have []string
					if b, err := t.comfy.get("/models/"+m.Directory, 4<<20); err == nil {
						_ = json.Unmarshal(b, &have)
					}
					installed[m.Directory] = have
				}
				state := "NOT INSTALLED"
				for _, have := range installed[m.Directory] {
					have = strings.ReplaceAll(have, "\\", "/")
					if have[strings.LastIndex(have, "/")+1:] == m.Name {
						state = "installed"
					}
				}
				if state != "installed" {
					lacking[m.Directory] = true
				}
				line := fmt.Sprintf("%s: %s", key, state)
				if repo, ok := hubRepo(m.URL); ok && state != "installed" {
					line += " (from " + repo + ")"
				}
				files = append(files, line)
			}
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Template %s — %s\n%s\n", tpl.Name, tpl.Title, truncate(tpl.Description, 500))
	if len(files) > 0 {
		b.WriteString("Model files it names:\n" + strings.Join(files, "\n") + "\n")
	}
	if len(lacking) > 0 {
		b.WriteString("Already installed in those folders. A different build of the same model (same family and version; other precision or a fine-tune) can stand in for a missing file:\n")
		dirs := make([]string, 0, len(lacking))
		for d := range lacking {
			dirs = append(dirs, d)
		}
		sort.Strings(dirs)
		for _, d := range dirs {
			have := "nothing"
			if len(installed[d]) > 0 {
				have = truncate(strings.Join(installed[d], ", "), 1500)
			}
			fmt.Fprintf(&b, "%s: %s\n", d, have)
		}
	}
	b.WriteString("\n" + SummarizeWorkflow(body, t.comfy.nodes))
	return b.String()
}

type tplGraph struct {
	Nodes []struct {
		Type       string `json:"type"`
		Properties struct {
			Models []struct {
				Name      string `json:"name"`
				URL       string `json:"url"`
				Directory string `json:"directory"`
			} `json:"models"`
		} `json:"properties"`
	} `json:"nodes"`
}

// hubRepo takes publisher/name out of a Hugging Face file address.
func hubRepo(address string) (string, bool) {
	rest, ok := strings.CutPrefix(address, hubAddress+"/")
	if !ok {
		return "", false
	}
	parts := strings.SplitN(rest, "/", 3)
	if len(parts) < 3 || !repoRE.MatchString(parts[0]+"/"+parts[1]) {
		return "", false
	}
	return parts[0] + "/" + parts[1], true
}
