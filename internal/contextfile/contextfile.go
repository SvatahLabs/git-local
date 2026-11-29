// Package contextfile reads the front matter of context files: handovers and
// learning pages (docs/agent-context.md, section 5). Front matter is a block
// of "key: value" lines between two "---" lines at the start of a file. Every
// key is optional; a reader falls back to the file name, the first heading
// and a recorded branch row. Unknown keys are kept.
package contextfile

import (
	"bytes"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Front matter keys and values.
const (
	KindAuthored   = "authored"
	KindMechanical = "mechanical"
)

// HeadLimit is how much of a file a reader needs: front matter, the first
// heading and a recorded branch row sit in its head.
const HeadLimit = 8 << 10

// PageLimit is how much of a learning page a reader takes its newest
// "updated:" line from.
const PageLimit = 1 << 20

// Field is one front matter line.
type Field struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

// FrontMatter is a parsed front matter block, in file order.
type FrontMatter struct {
	Fields []Field
	// End is the offset of the body, just after the closing "---" line.
	End int
}

// Get returns the value of key, or "".
func (f FrontMatter) Get(key string) string {
	for _, field := range f.Fields {
		if field.Key == key {
			return field.Value
		}
	}
	return ""
}

var keyLine = regexp.MustCompile(`^([a-z][a-z0-9_-]*):[ \t]*(.*)$`)

// Parse reads the front matter at the start of data. It reports false when
// data has none, or the block isn't closed or holds a line that isn't
// "key: value" (a reader then falls back as if there were none).
func Parse(data []byte) (FrontMatter, bool) {
	var first []byte
	switch {
	case bytes.HasPrefix(data, []byte("---\n")):
		first = []byte("---\n")
	case bytes.HasPrefix(data, []byte("---\r\n")):
		first = []byte("---\r\n")
	default:
		return FrontMatter{}, false
	}
	var f FrontMatter
	rest := data[len(first):]
	offset := len(first)
	for len(rest) > 0 {
		line, next, found := bytes.Cut(rest, []byte("\n"))
		if !found {
			return FrontMatter{}, false
		}
		offset += len(line) + 1
		rest = next
		text := strings.TrimSuffix(string(line), "\r")
		if text == "---" {
			f.End = offset
			return f, true
		}
		m := keyLine.FindStringSubmatch(text)
		if m == nil {
			return FrontMatter{}, false
		}
		f.Fields = append(f.Fields, Field{Key: m[1], Value: unquote(strings.TrimSpace(m[2]))})
	}
	return FrontMatter{}, false
}

// unquote reads a double- or single-quoted YAML scalar; anything else is
// taken as written.
func unquote(value string) string {
	if len(value) >= 2 && value[0] == '"' && value[len(value)-1] == '"' {
		if s, err := strconv.Unquote(value); err == nil {
			return s
		}
	}
	if len(value) >= 2 && value[0] == '\'' && value[len(value)-1] == '\'' {
		return strings.ReplaceAll(value[1:len(value)-1], "''", "'")
	}
	return value
}

// Handover is what a reader knows about a handover.
type Handover struct {
	Topic    string `json:"topic"`
	Title    string `json:"title"`
	Branch   string `json:"branch,omitempty"`
	Worktree string `json:"worktree,omitempty"`
	Status   string `json:"status,omitempty"`
	Kind     string `json:"kind"`
	Updated  string `json:"updated"`
	// FrontMatter reports whether the file had front matter.
	FrontMatter bool `json:"frontMatter"`
}

var (
	datePrefix = regexp.MustCompile(`^(\d{4}-\d{2}-\d{2})(?:-\d{4})?-`)
	branchRow  = regexp.MustCompile("(?m)^\\| Branch / HEAD \\| `([^`]+)`")
)

// ReadHandover reads a handover named name (its base name) from the head of
// its content. Without front matter: the date comes from the name's
// YYYY-MM-DD prefix, else modified; the topic from the name; the title from
// the first heading; the branch from a "| Branch / HEAD | `x` |" row; and a
// name ending in -compact.md is mechanical.
func ReadHandover(name string, head []byte, modified time.Time) Handover {
	f, ok := Parse(head)
	body := head
	if ok {
		body = head[f.End:]
	}
	h := Handover{FrontMatter: ok, Topic: f.Get("topic"), Branch: f.Get("branch"), Worktree: f.Get("worktree"), Status: f.Get("status"), Kind: f.Get("kind"), Updated: f.Get("updated"), Title: Title(body)}
	stem := strings.TrimSuffix(name, ".md")
	m := datePrefix.FindStringSubmatchIndex(stem)
	if h.Updated == "" {
		if m != nil {
			h.Updated = stem[m[2]:m[3]]
		} else {
			h.Updated = modified.UTC().Format(time.DateOnly)
		}
	}
	if h.Topic == "" {
		topic := stem
		if m != nil {
			topic = stem[m[1]:]
		}
		h.Topic = strings.TrimSuffix(topic, "-compact")
	}
	if h.Branch == "" {
		if b := branchRow.FindSubmatch(body); b != nil {
			h.Branch = string(b[1])
		}
	}
	if h.Kind != KindAuthored && h.Kind != KindMechanical {
		h.Kind = KindAuthored
		if strings.HasSuffix(name, "-compact.md") {
			h.Kind = KindMechanical
		}
	}
	return h
}

// Page is what a reader knows about a learning page.
type Page struct {
	Area        string `json:"area"`
	Title       string `json:"title"`
	Updated     string `json:"updated"`
	FrontMatter bool   `json:"frontMatter"`
}

var updatedLine = regexp.MustCompile(`(?m)^updated:[ \t]*(\d{4}-\d{2}-\d{2})[ \t\r]*$`)

// ReadPage reads a learning page named name (<area>-<topic>.md) from its
// content (the first PageLimit bytes). Without front matter: the area is the
// name up to the first "-" (index for README.md), the date the newest
// "updated:" line, else modified.
func ReadPage(name string, head []byte, modified time.Time) Page {
	f, ok := Parse(head)
	body := head
	if ok {
		body = head[f.End:]
	}
	p := Page{FrontMatter: ok, Area: f.Get("area"), Updated: f.Get("updated"), Title: Title(body)}
	if p.Area == "" {
		p.Area, _, _ = strings.Cut(strings.TrimSuffix(name, ".md"), "-")
		if name == "README.md" {
			p.Area = "index"
		}
	}
	if p.Updated == "" {
		for _, m := range updatedLine.FindAllSubmatch(body, -1) {
			if d := string(m[1]); d > p.Updated {
				p.Updated = d
			}
		}
		if p.Updated == "" {
			p.Updated = modified.UTC().Format(time.DateOnly)
		}
	}
	return p
}

// Title returns the text of the first Markdown heading in body, or "".
func Title(body []byte) string {
	for len(body) > 0 {
		line, rest, _ := bytes.Cut(body, []byte("\n"))
		body = rest
		text := strings.TrimSpace(string(line))
		if strings.HasPrefix(text, "#") {
			return strings.TrimSpace(strings.TrimLeft(text, "#"))
		}
	}
	return ""
}
