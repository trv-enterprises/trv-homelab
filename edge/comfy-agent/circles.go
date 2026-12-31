package main

import "strings"

// A small model that cannot find something tends to search for it again under
// slightly different words, and each failure makes the next one likelier. A
// sentence asking it to stop does not work, so the program counts lookups
// that brought nothing new, and past the limit takes the tools away and asks
// for an answer.

const (
	nudgeAfter   = 3  // unproductive lookups in a row before a hint
	stopAfter    = 6  // …before the tools are taken away
	stopAfterAll = 14 // the same, counted over the whole request
)

type circles struct {
	calls     map[string]bool // exact calls made
	lines     map[string]bool // search result lines already shown
	row       int
	templates bool // the model has been shown templates in this request
	total     int
}

func newCircles() *circles {
	return &circles{calls: map[string]bool{}, lines: map[string]bool{}}
}

// repeated reports whether this exact lookup was already made.
func (c *circles) repeated(name, args string) bool {
	sig := name + " " + args
	if c.calls[sig] {
		return true
	}
	c.calls[sig] = true
	return false
}

// note records what a call brought, and returns a hint to add to its result.
func (c *circles) note(name, result string, repeated bool) string {
	fresh := !repeated && !strings.HasPrefix(result, "Error")
	if name == "search_nodes" || name == "search_templates" {
		fresh = false
		if !strings.HasPrefix(result, "No ") && !strings.HasPrefix(result, "Error") {
			for _, l := range strings.Split(result, "\n") {
				if l = strings.TrimSpace(l); l != "" && !strings.HasPrefix(l, "(") && !c.lines[l] {
					c.lines[l], fresh = true, true
				}
			}
		}
	}
	if fresh {
		c.row = 0
		return ""
	}
	c.row++
	c.total++
	if c.row != nudgeAfter {
		return ""
	}
	return "\n\nYour last lookups brought nothing new; more words for the same thing will not either. Look at it from another side: search_templates for the task shows which nodes and files belong together, and search_nodes with output_type shows every node that produces a given connection type (a model file is often loaded by a general loader that does not carry the model's name). Otherwise answer with what you have."
}

func (c *circles) stuck() bool { return c.row >= stopAfter || c.total >= stopAfterAll }

const answerNow = `(Automatic note from the program, not typed by the user.) Looking things up has ended for this request and no tools are available now. Answer the user's request in plain text from what you found above. Say what you are sure of, what you could not find, and what is not installed. Do not claim to have saved or requested anything unless a result above says so.`

// withoutCalls removes tool requests a model writes as text when it has no tools.
func withoutCalls(text string) string {
	if i := strings.Index(text, "<tool_call"); i >= 0 {
		text = text[:i]
	}
	return strings.TrimSpace(text)
}
