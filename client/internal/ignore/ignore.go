// Package ignore matches paths against gitignore-style patterns (the spec's defaults plus .syncvaultignore).
package ignore

import (
	"regexp"
	"strings"
)

// Defaults are ignored in every sync folder.
var Defaults = []string{
	".DS_Store", "Thumbs.db", "desktop.ini", "~$*", "*.swp", "*.tmp", ".~lock.*#", ".syncvault/",
}

type rule struct {
	re      *regexp.Regexp
	negate  bool
	dirOnly bool
}

// Matcher holds compiled rules; the last matching rule wins, as in gitignore.
type Matcher struct{ rules []rule }

// New compiles patterns (lines of a .syncvaultignore file, or Defaults).
// Supported: comments (#), blank lines, ! negation, \# and \! escapes, leading / (anchored to the root),
// trailing / (folders only), *, ?, [..] and **.
func New(lines ...[]string) *Matcher {
	m := &Matcher{}
	for _, ls := range lines {
		for _, l := range ls {
			if r, ok := compile(l); ok {
				m.rules = append(m.rules, r)
			}
		}
	}
	return m
}

func compile(line string) (rule, bool) {
	line = strings.TrimRight(line, " \t\r")
	if line == "" || strings.HasPrefix(line, "#") {
		return rule{}, false
	}
	var r rule
	if strings.HasPrefix(line, "!") {
		r.negate, line = true, line[1:]
	} else if strings.HasPrefix(line, `\#`) || strings.HasPrefix(line, `\!`) {
		line = line[1:]
	}
	if strings.HasSuffix(line, "/") {
		r.dirOnly, line = true, strings.TrimSuffix(line, "/")
	}
	// A pattern with a slash (other than a trailing one) is relative to the root; otherwise it matches a name at any depth.
	anchored := strings.Contains(line, "/")
	line = strings.TrimPrefix(line, "/")
	if line == "" {
		return rule{}, false
	}
	var b strings.Builder
	b.WriteString("^")
	if !anchored {
		b.WriteString("(?:.*/)?")
	}
	for i := 0; i < len(line); i++ {
		c := line[i]
		switch {
		case c == '*' && strings.HasPrefix(line[i:], "**/"):
			b.WriteString("(?:.*/)?")
			i += 2
		case c == '*' && strings.HasPrefix(line[i:], "**"):
			b.WriteString(".*")
			i++
		case c == '*':
			b.WriteString("[^/]*")
		case c == '?':
			b.WriteString("[^/]")
		case c == '[':
			if j := strings.IndexByte(line[i:], ']'); j > 0 {
				class := line[i+1 : i+j]
				if strings.HasPrefix(class, "!") {
					class = "^" + class[1:]
				}
				b.WriteString("[" + class + "]")
				i += j
			} else {
				b.WriteString(`\[`)
			}
		case c == '\\' && i+1 < len(line):
			i++
			b.WriteString(regexp.QuoteMeta(string(line[i])))
		default:
			b.WriteString(regexp.QuoteMeta(string(c)))
		}
	}
	b.WriteString("$")
	re, err := regexp.Compile(b.String())
	if err != nil {
		return rule{}, false
	}
	r.re = re
	return r, true
}

// Match reports whether path (relative to the root, "/"-separated) is ignored. A path inside an ignored
// folder is ignored too, so callers may check paths without walking their parents first.
func (m *Matcher) Match(path string, isDir bool) bool {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	for i := 1; i < len(parts); i++ {
		if m.match(strings.Join(parts[:i], "/"), true) {
			return true
		}
	}
	return m.match(strings.Join(parts, "/"), isDir)
}

func (m *Matcher) match(path string, isDir bool) bool {
	ignored := false
	for _, r := range m.rules {
		if r.dirOnly && !isDir {
			continue
		}
		if r.re.MatchString(path) {
			ignored = !r.negate
		}
	}
	return ignored
}
