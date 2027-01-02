package gap

import (
	"errors"
	"fmt"
	"io/fs"
	"strconv"
	"strings"

	"github.com/joyautomation/reef/internal/manifest"
)

// What a design may have in the folder site/ where CheckDesign looks at it. A design that a person gives to
// `reef gap` has no such bound.
const (
	MaxSiteFiles = 2000
	MaxSiteDepth = 10
	MaxSiteBytes = 64 << 20
)

// Problem is one reason why a design doesn't load.
type Problem struct {
	File string `json:"file"`
	Line int    `json:"line,omitempty"` // 0: not known, or none
	Text string `json:"text"`           // as `reef gap` says it
}

// CheckDesign lists why LoadDesign would refuse the design of a system repo, with the line where there is one. Such a
// design is a `reef: 1` one: the other format has its units elsewhere, so one in it is a problem here. What is in
// the files of units/ isn't read. shown holds the first max of them, and all is how many there are.
func CheckDesign(fsys fs.FS, max int) (shown []Problem, all int) {
	fsys = withoutGit{fsys}
	if why := siteBounds(fsys); why != "" {
		return []Problem{{File: manifest.SiteDir, Text: why}}, 1
	}
	d, texts := designOf(fsys)
	if d.Site != nil && d.Site.Format() != manifest.FormatReef {
		return []Problem{{File: "site.yaml", Line: 1, Text: "site.yaml: a system repo's design has the format line `reef: 1`, and this one is in another format"}}, 1
	}
	// A `reef: 1` design needs no tests.yaml. The loader can't know that when it couldn't read site.yaml.
	if _, err := fs.Stat(fsys, "tests.yaml"); d.Site == nil && errors.Is(err, fs.ErrNotExist) {
		var rest []string
		for _, t := range texts {
			if !strings.HasPrefix(t, "tests.yaml: ") {
				rest = append(rest, t)
			}
		}
		texts = rest
	}
	if entries, err := fs.ReadDir(fsys, "."); err != nil {
		texts = append(texts, said(err))
	} else {
		for _, e := range entries {
			if manifest.FormatReef.RightKind(e.Name(), e.IsDir()) {
				continue
			}
			is, want := "file", "folder"
			if e.IsDir() {
				is, want = want, is
			}
			texts = append(texts, fmt.Sprintf("%s is a %s, and a %s belongs there", e.Name(), is, want))
		}
	}
	return withLines(fsys, texts[:min(len(texts), max)]), len(texts)
}

// siteBounds says what the folder site/ has too much of, "" for nothing.
func siteBounds(fsys fs.FS) string {
	files, size := 0, int64(0)
	var why string
	err := fs.WalkDir(fsys, manifest.SiteDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil // the loader says it, in its words
		}
		switch files++; {
		case files > MaxSiteFiles:
			why = fmt.Sprintf("the folder %s/ has more than %d files and folders", manifest.SiteDir, MaxSiteFiles)
		case strings.Count(p, "/") > MaxSiteDepth:
			why = fmt.Sprintf("the folder %s/ has folders more than %d deep", manifest.SiteDir, MaxSiteDepth)
		case d.Type().IsRegular():
			if st, err := d.Info(); err == nil {
				size += st.Size()
			}
			if size > MaxSiteBytes {
				why = fmt.Sprintf("the files in %s/ are larger than %d MiB together", manifest.SiteDir, MaxSiteBytes>>20)
			}
		}
		if why != "" {
			return fs.SkipAll
		}
		return nil
	})
	if err != nil && why == "" && !errors.Is(err, fs.ErrNotExist) {
		return said(err)
	}
	return why
}

// yamlLine is the first line that a YAML error names, 0 for none.
func yamlLine(s string) int {
	for {
		_, rest, ok := strings.Cut(s, "line ")
		if !ok {
			return 0
		}
		n := 0
		for n < len(rest) && rest[n] >= '0' && rest[n] <= '9' {
			n++
		}
		if line, err := strconv.Atoi(rest[:n]); err == nil {
			return line
		}
		s = rest
	}
}

// firstQuoted is the first text in quotes, as it was before.
func firstQuoted(s string) (string, bool) {
	i := strings.IndexByte(s, '"')
	if i < 0 {
		return "", false
	}
	q, err := strconv.QuotedPrefix(s[i:])
	if err != nil {
		return "", false
	}
	s, err = strconv.Unquote(q)
	return s, err == nil
}

// withLines finds the file and the line that each text speaks of.
func withLines(fsys fs.FS, texts []string) []Problem {
	lines := map[string]*manifest.Lines{}
	of := func(file string) *manifest.Lines {
		if l, ok := lines[file]; ok {
			return l
		}
		var l *manifest.Lines
		if raw, err := fs.ReadFile(fsys, file); err == nil {
			l = manifest.LinesOf(raw)
		}
		lines[file] = l
		return l
	}
	out := make([]Problem, 0, len(texts))
	for _, t := range texts {
		p := Problem{Text: t}
		file, rest, ok := strings.Cut(t, ": ")
		switch {
		case !ok || file != "site.yaml" && file != "tests.yaml":
			p.File, _, _ = strings.Cut(t, " ") // "<path> is ...", "site/x: nothing ..."
			p.File = strings.TrimSuffix(p.File, ":")
		case file == "site.yaml":
			p.File = file
			at, _, _ := strings.Cut(rest, ": ")
			p.Line = of(file).At(at)
		default:
			p.File = file
			n := 0
			if strings.HasSuffix(rest, " has no id") {
				fmt.Sscanf(rest, "test %d", &n)
			}
			if n > 0 {
				p.Line = of(file).At(fmt.Sprintf("tests[%d]", n-1))
			} else if id, ok := firstQuoted(rest); ok {
				p.Line = of(file).Item("tests", "id", id)
			}
		}
		if p.Line == 0 && (file == "site.yaml" || file == "tests.yaml") {
			p.Line = yamlLine(rest)
		}
		out = append(out, p)
	}
	return out
}
