package gap

import (
	"fmt"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/joyautomation/reef/internal/manifest"
)

// CheckDesign says what LoadDesign says, and on which line.
func TestCheckDesignSaysWhatLoadingSays(t *testing.T) {
	if got, all := CheckDesign(reefDesign(), 10); all != 0 || len(got) != 0 {
		t.Fatalf("a good design: %+v", got)
	}
	site := string(reefDesign()["site.yaml"].Data)
	for name, c := range map[string]struct {
		file, text string
		at         string // the file that it is in
		line       int
		says       string
	}{
		"no YAML":                 {"site.yaml", "reef: 1\nsite: {id: x\n", "site.yaml", 0, "site.yaml: "},
		"an unknown key":          {"site.yaml", site + "nonsense: 1\n", "site.yaml", 12, "nonsense"},
		"a device in no place":    {"site.yaml", strings.Replace(site, "node1: {kind: server, in: p", "node1: {kind: server, in: q", 1), "site.yaml", 8, "devices.node1"},
		"a unit that isn't there": {"site.yaml", strings.Replace(site, "unit: unit-a}}}", "unit: unit-c}}}", 1), "site.yaml", 9, "unit-c"},
		"a test of nothing":       {"tests.yaml", "tests:\n- {id: a, title: T, covers: [unit-a], mode: auto}\n- {id: b, title: T, covers: [gone], mode: auto}\n", "tests.yaml", 3, `"gone"`},
		"a test without an id":    {"tests.yaml", "tests:\n- {id: a, title: T, covers: [unit-a], mode: auto}\n- {title: T, covers: [unit-a], mode: auto}\n", "tests.yaml", 3, "no id"},
		"tests with a wrong key":  {"tests.yaml", "tests:\n- {id: a, titel: T, covers: [unit-a], mode: auto}\n", "tests.yaml", 2, "titel"},
		"a file nothing names":    {"site/stray", "x", "site/stray", 0, "nothing in site.yaml names"},
	} {
		d := with(reefDesign(), c.file, c.text)
		_, err := LoadDesign(d)
		got, all := CheckDesign(d, 10)
		if err == nil || all == 0 || all != len(got) {
			t.Errorf("%s: loading says %v, the check %+v", name, err, got)
			continue
		}
		found := false
		for _, p := range got {
			if !strings.Contains(err.Error(), p.Text) {
				t.Errorf("%s: %q isn't what loading says: %v", name, p.Text, err)
			}
			found = found || p.File == c.at && (p.Line == c.line || c.line == 0) && strings.Contains(p.Text, c.says)
		}
		if !found {
			t.Errorf("%s: %+v", name, got)
		}
	}
}

func TestCheckDesignHoldsToTheSystemRepo(t *testing.T) {
	argonaut := fstest.MapFS{"site.yaml": {Data: []byte("argonaut: 1\nsite: {id: x}\n")}, "tests.yaml": {Data: []byte("tests: []\n")}}
	if got, all := CheckDesign(argonaut, 10); all != 1 || !strings.Contains(got[0].Text, "`reef: 1`") {
		t.Errorf("the other format: %+v", got)
	}
	bare := fstest.MapFS{"site.yaml": {Data: []byte("reef: 1\nsite: {id: x}\nnonsense: 1\n")}}
	if got, all := CheckDesign(bare, 10); all != 1 || got[0].File != "site.yaml" || got[0].Line != 3 {
		t.Errorf("a broken design without tests.yaml, which it needn't have: %+v", got)
	}
	d := reefDesign()
	delete(d, "approvers.yaml")
	if got, _ := CheckDesign(with(d, "approvers.yaml/x", "x"), 10); len(got) != 1 || !strings.Contains(got[0].Text, "approvers.yaml is a folder") {
		t.Errorf("a folder for a file: %+v", got)
	}
}

func TestCheckDesignIsBounded(t *testing.T) {
	many := reefDesign()
	for i := range MaxSiteFiles {
		many[fmt.Sprintf("site/f%d", i)] = &fstest.MapFile{Data: []byte("x")}
	}
	large := reefDesign()
	for i := range 9 {
		large[fmt.Sprintf("site/f%d", i)] = &fstest.MapFile{Data: make([]byte, 8<<20)}
	}
	deep := with(reefDesign(), "site/"+strings.Repeat("d/", MaxSiteDepth+1)+"x", "x")
	for want, d := range map[string]fstest.MapFS{"more than 2000": many, "larger than 64 MiB": large, "more than 10 deep": deep} {
		if got, all := CheckDesign(d, 10); all != 1 || !strings.Contains(got[0].Text, want) {
			t.Errorf("%s: %d %+v", want, all, got[:min(len(got), 2)])
		}
	}
	some := reefDesign()
	for i := range 30 {
		some[fmt.Sprintf("site/f%d", i)] = &fstest.MapFile{Data: []byte("x")}
	}
	if got, all := CheckDesign(some, 10); len(got) != 10 || all != 30 {
		t.Errorf("%d of %d", len(got), all)
	}
}

func TestLinesOfAPath(t *testing.T) {
	l := manifest.LinesOf([]byte("a:\n  b.c:\n    d: 1\n  b:\n    e: 2\nl:\n- x: 1\n- y: {z: 2}\n"))
	for path, want := range map[string]int{"a": 1, "a.b.c.d": 3, "a.b.e": 5, "a.b.gone": 4, "l[1].y.z": 8, "l[7]": 6, "l[-1]": 6, "gone": 0, "": 0, "a..": 1, "l[": 6, "l.x": 6} {
		if got := l.At(path); got != want {
			t.Errorf("%q: %d, not %d", path, got, want)
		}
	}
	if got := manifest.LinesOf([]byte("a: [")).At("a"); got != 0 {
		t.Error(got)
	}
}
