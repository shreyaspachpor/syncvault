package ignore

import "testing"

func TestMatch(t *testing.T) {
	m := New(Defaults, []string{
		"# comment",
		"",
		"build/",
		"/root-only.txt",
		"*.log",
		"!keep.log",
		"docs/**/draft.md",
		"a?c",
		"[ab]x",
		`\#hash`,
	})
	cases := []struct {
		path  string
		isDir bool
		want  bool
	}{
		{".DS_Store", false, true},
		{"photos/.DS_Store", false, true},
		{"Thumbs.db", false, true},
		{"~$report.docx", false, true},
		{"notes.swp", false, true},
		{"x.tmp", false, true},
		{".~lock.report.odt#", false, true},
		{".syncvault", true, true},
		{".syncvault/tmp/abc", false, true},
		{"build", true, true},
		{"build", false, false}, // trailing slash: folders only
		{"src/build/out.o", false, true},
		{"root-only.txt", false, true},
		{"sub/root-only.txt", false, false},
		{"app.log", false, true},
		{"deep/app.log", false, true},
		{"keep.log", false, false},
		{"docs/draft.md", false, true},
		{"docs/a/b/draft.md", false, true},
		{"other/draft.md", false, false},
		{"abc", false, true},
		{"abbc", false, false},
		{"ax", false, true},
		{"cx", false, false},
		{"#hash", false, true},
		{"report.pdf", false, false},
		{"desktop.ini.bak", false, false},
	}
	for _, c := range cases {
		if got := m.Match(c.path, c.isDir); got != c.want {
			t.Errorf("Match(%q, dir=%v) = %v, want %v", c.path, c.isDir, got, c.want)
		}
	}
}
