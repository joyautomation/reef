package gate

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/reef/internal/builder"
	"github.com/joyautomation/reef/internal/sandbox"
	"github.com/joyautomation/reef/internal/store"
)

const (
	siteGood = `reef: 1
site: {id: x}
places: {p: {kind: site}}
devices:
  sw1: {kind: switch, in: p, switch: {os: fsos, config: site/sw1.tmpl}}
  plc1: {kind: plc, in: p, plc: {addr: 10.20.0.8, cuttle: {instance: dev-1, unit: well}}}
`
	siteBad   = "reef: 1\nsite: {id: x}\nnonsense: 1\n"
	siteOther = "argonaut: 1\nsite: {id: x}\n"
	sysBoth   = "version: 1\ninstances:\n  - name: dev-1\nassign:\n  - { unit: well, on: dev-1 }\n  - { unit: tank, on: dev-1 }\n"
	sysTank   = "version: 1\ninstances:\n  - name: dev-1\nassign:\n  - { unit: tank, on: dev-1 }\n"
	sysMoved  = "version: 1\ninstances:\n  - name: dev-1\n  - name: dev-2\nassign:\n  - { unit: well, on: dev-2 }\n  - { unit: tank, on: dev-1 }\nroles: [{ role: builder, on: dev-1 }]\n"
	// An instance that runs no unit, and without it.
	sysTwo = "version: 1\ninstances:\n  - name: dev-1\n  - name: dev-2\nassign:\n  - { unit: well, on: dev-1 }\n  - { unit: tank, on: dev-1 }\nroles: [{ role: builder, on: dev-1 }]\n"
	sysOne = "version: 1\ninstances:\n  - name: dev-1\nassign:\n  - { unit: well, on: dev-1 }\n  - { unit: tank, on: dev-1 }\nroles: [{ role: builder, on: dev-1 }]\n"
	// The instance that the design names has another name.
	sysRenamed = "version: 1\ninstances:\n  - name: dev-9\nassign:\n  - { unit: well, on: dev-9 }\n  - { unit: tank, on: dev-9 }\n"
)

type tree map[string]string

// siteGate has a gate, and makes exports of two units with more files. "" takes a file out.
func siteGate(t *testing.T) (*Gate, func(name string, more ...tree) string) {
	t.Helper()
	g, exp := setup(t, map[string]map[string]string{})
	return g, func(name string, more ...tree) string {
		dir := filepath.Join(filepath.Dir(exp), name)
		all := tree{"system.yaml": sysBoth, "site.yaml": siteGood, "site/sw1.tmpl": "hostname x\n"}
		for _, u := range []string{"well", "tank"} {
			all["units/"+u+"/nautilus.yaml"] = "name: " + u + "\n"
			all["units/"+u+"/check.json"] = `{"schema":1,"files":1,"errors":0,"diagnostics":[]}`
			all["units/"+u+"/a_test.yaml"] = "x"
			all["units/"+u+"/test.json"] = `{"schema":1,"passed":1,"failed":0,"skipped":0,"results":[]}`
		}
		for _, m := range more {
			for p, text := range m {
				all[p] = text
			}
		}
		for p, text := range all {
			if text == "" {
				continue
			}
			p = filepath.Join(dir, p)
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		return dir
	}
}

// siteSaid is what the gate says of the design, and how badly: "" for nothing.
func siteSaid(t *testing.T, g *Gate, spec builder.GateSpec) (sev store.DiagSeverity, text string) {
	t.Helper()
	steps, err := g.Run(context.Background(), spec)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range steps {
		for _, d := range s.Diagnostics {
			if d.ID != siteBroken && d.ID != siteNotRun && d.ID != "reef/unchecked" {
				continue
			}
			if sev != "" && sev != d.Severity {
				t.Errorf("two severities: %+v", s.Diagnostics)
			}
			sev = d.Severity
			text += d.File + ":" + string(rune('0'+d.Line)) + " " + d.Message + "\n"
			if d.Severity == store.SevError && s.OK {
				t.Errorf("an error in a step that is OK: %+v", s)
			}
			if d.Severity == store.SevWarning && !s.OK {
				t.Errorf("a warning failed the step: %+v", s)
			}
		}
	}
	return sev, text
}

func TestTheDesignIsCheckedInTheGate(t *testing.T) {
	g, export := siteGate(t)
	base, badBase := export("base"), export("bad-base", tree{"site.yaml": siteBad})
	two := export("two", tree{"system.yaml": sysTwo})
	type m = builder.GateSpec
	const no, warns, fails = store.DiagSeverity(""), store.SevWarning, store.SevError
	for _, c := range []struct {
		name string
		tree tree
		spec m
		want store.DiagSeverity
		says string
	}{
		// What the design itself says.
		{"a good design", nil, m{Changed: []string{"site.yaml", "site/sw1.tmpl"}}, no, ""},
		{"with tests", tree{"tests.yaml": "tests: []\n"}, m{Changed: []string{"tests.yaml"}}, no, ""},
		{"a wrong key", tree{"site.yaml": siteBad}, m{Changed: []string{"site.yaml"}}, fails, "site.yaml:3 "},
		{"a file that is gone", tree{"site/sw1.tmpl": ""}, m{Changed: []string{"site/sw1.tmpl"}}, fails, "site.yaml:5 "},
		{"a template that doesn't parse", tree{"site/sw1.tmpl": "{{"}, m{Changed: []string{"site/sw1.tmpl"}}, fails, "does not render"},
		{"a stray file", tree{"site/x": "x"}, m{Changed: []string{"site/x"}}, fails, "site/x:0 "},
		{"tests of nothing", tree{"tests.yaml": "tests: [{id: a, title: T, covers: [gone], mode: auto}]\n"}, m{Changed: []string{"tests.yaml"}}, fails, "tests.yaml:1 "},
		{"the other format", tree{"site.yaml": siteOther, "site/sw1.tmpl": ""}, m{Changed: []string{"site.yaml"}}, fails, "`reef: 1`"},
		// What it speaks of.
		{"a unit's plant.yaml", tree{"units/well/plant.yaml": "equipment: {}\n"}, m{Units: []string{"well"}, Changed: []string{"units/well/plant.yaml"}, SiteBase: base}, no, ""},
		{"an instance has another name", tree{"system.yaml": sysRenamed}, m{Changed: []string{"system.yaml"}, SiteBase: base}, fails, `"dev-1"`},
		// What changes system.yaml alone and undoes, moves or stops.
		{"a move", tree{"system.yaml": sysMoved}, m{Changed: []string{"system.yaml"}, SiteBase: base}, no, ""},
		{"a stop", tree{"system.yaml": sysTank}, m{Changed: []string{"system.yaml"}, SiteBase: base}, warns, "takes units or instances off and adds none"},
		{"a stop that takes the folder too", tree{"system.yaml": sysTank, "units/well/nautilus.yaml": "", "units/well/check.json": "", "units/well/a_test.yaml": "", "units/well/test.json": ""},
			m{Changed: []string{"system.yaml", "units/well/nautilus.yaml"}, Removed: []string{"well"}, SiteBase: base}, warns, "takes units or instances off and adds none"},
		{"an instance taken off", tree{"system.yaml": sysOne, "site.yaml": strings.Replace(siteGood, "instance: dev-1", "instance: dev-2", 1)}, m{Changed: []string{"system.yaml"}, SiteBase: two}, warns, "takes units or instances off and adds none"},
		{"a stop beside a design that was broken before", tree{"system.yaml": sysTank, "site.yaml": siteBad}, m{Changed: []string{"system.yaml"}, SiteBase: badBase}, warns, "takes units or instances off and adds none"},
		{"a stop with a design that breaks", tree{"system.yaml": sysTank, "site.yaml": siteBad}, m{Changed: []string{"system.yaml", "site.yaml"}}, fails, "site.yaml:3 "},
		// A design that is broken on main already.
		{"a move beside a broken design", tree{"system.yaml": sysMoved, "site.yaml": siteBad}, m{Changed: []string{"system.yaml"}, SiteBase: badBase}, warns, "before this change either"},
		{"a unit's files beside a broken design", tree{"site.yaml": siteBad}, m{Units: []string{"well"}, Changed: []string{"units/well/main.st"}}, no, ""},
		{"the broken design itself, changed", tree{"site.yaml": siteBad + "more: 1\n"}, m{Changed: []string{"site.yaml"}}, fails, "line 4: field more"},
		// A change of the design itself has none of the excuses, whatever the gate knows of before.
		{"the broken design itself, with what was before", tree{"site.yaml": siteBad + "more: 1\n"}, m{Changed: []string{"site.yaml", "system.yaml"}, SiteBase: badBase}, fails, "line 4: field more"},
		{"a stop and a broken design, with what was before", tree{"system.yaml": sysTank, "site.yaml": siteBad}, m{Changed: []string{"system.yaml", "site.yaml"}, SiteBase: base}, fails, "site.yaml:3 "},
		{"a move, and nothing known of before", tree{"system.yaml": sysMoved, "site.yaml": siteBad}, m{Changed: []string{"system.yaml"}}, fails, "site.yaml:3 "},
		// A revert passes whatever it leaves.
		{"a revert to a broken design", tree{"site.yaml": siteBad}, m{Changed: []string{"site.yaml"}, Revert: true}, warns, "stops no revert"},
		{"a revert that leaves a stray file", tree{"site/x": "x"}, m{Changed: []string{"site/x"}, Revert: true}, warns, "stops no revert"},
		{"a revert to the other format", tree{"site.yaml": siteOther}, m{Changed: []string{"site.yaml"}, Revert: true}, warns, "stops no revert"},
		{"a revert of an instance's name", tree{"system.yaml": sysRenamed}, m{Changed: []string{"system.yaml"}, Revert: true}, warns, "stops no revert"},
		{"a revert of the whole design", tree{"site.yaml": "", "site/sw1.tmpl": ""}, m{Changed: []string{"site.yaml", "site/sw1.tmpl"}, Revert: true}, no, ""},
		{"a revert that leaves tests without a design", tree{"site.yaml": "", "site/sw1.tmpl": "", "tests.yaml": "x"}, m{Changed: []string{"site.yaml", "tests.yaml"}, Revert: true}, no, ""},
		// Without site.yaml nothing answers for these files, as before.
		{"no site.yaml", tree{"site.yaml": "", "site/sw1.tmpl": ""}, m{Changed: []string{"system.yaml"}}, no, ""},
		{"no site.yaml, and a file of it", tree{"site.yaml": "", "tests.yaml": "tests: []\n"}, m{Changed: []string{"tests.yaml"}}, fails, "tests.yaml"},
		// Other names are no part of the design.
		{"other case", tree{"Site.yaml": "x"}, m{Changed: []string{"Site.yaml"}}, fails, "covers"},
		{"another folder", tree{"sites/x": "x"}, m{Changed: []string{"sites/x"}}, fails, "covers"},
		{"who approves", tree{"approvers.yaml": "x"}, m{Changed: []string{"approvers.yaml"}}, fails, "covers"},
		{"a look at the drawings alone", tree{"site.yaml": siteBad}, m{Units: []string{"well"}, Look: true}, no, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			c.spec.Dir = export(strings.ReplaceAll(c.name, " ", "-"), c.tree)
			if sev, text := siteSaid(t, g, c.spec); sev != c.want || !strings.Contains(text, c.says) {
				t.Errorf("%q, and not %q with %q:\n%s", sev, c.want, c.says, text)
			}
		})
	}
}

// A check that comes to no answer fails a change and stops no revert.
func TestADesignThatTheCheckCantFinish(t *testing.T) {
	g, export := siteGate(t)
	dir := export("x")
	slow, full, mad := *new(Gate), *new(Gate), *new(Gate)
	for _, x := range []*Gate{&slow, &full, &mad} {
		x.Naut, x.Scratch, x.Runner, x.Timeout = g.Naut, g.Scratch, g.Runner, g.Timeout
	}
	slow.Timeout = time.Nanosecond
	full.Runner = ends{code: 137, err: sandbox.ErrOOM}
	mad.Runner = ends{code: 2, out: "{"}
	for want, x := range map[string]*Gate{"longer than": &slow, "more memory": &full, "ended with 2": &mad} {
		for _, revert := range []bool{false, true} {
			sev, text := siteSaid(t, x, builder.GateSpec{Dir: dir, Changed: []string{"site.yaml"}, Revert: revert})
			if revert && sev != store.SevWarning || !revert && sev != store.SevError || !strings.Contains(text, want) {
				t.Errorf("%s, revert %t: %q %s", want, revert, sev, text)
			}
		}
	}
}

// What a design says is cleaned, and cut, and a link in the tree is not followed.
func TestTheDesignsTextIsCleaned(t *testing.T) {
	g, export := siteGate(t)
	var many strings.Builder
	many.WriteString(siteBad)
	many.WriteString("\"a\\e[31m\\u202e" + strings.Repeat("x", 9000) + "\": 1\n")
	dir := export("loud", tree{"site.yaml": many.String()})
	if sev, text := siteSaid(t, g, builder.GateSpec{Dir: dir, Changed: []string{"site.yaml"}}); sev != store.SevError || strings.ContainsAny(text, "\x1b\u202e") || len(text) > 3*maxMessage {
		t.Errorf("%q, %d bytes", sev, len(text))
	}
	strays := tree{}
	for i := range 200 {
		strays["site/f"+strings.Repeat("x", i)] = "x"
	}
	if _, text := siteSaid(t, g, builder.GateSpec{Dir: export("strays", strays), Changed: []string{"site/f"}}); strings.Count(text, "\n") != maxDesign+1 || !strings.Contains(text, "and 150 more problems") {
		t.Errorf("%s", text)
	}
	linked := export("linked", tree{"site/sw1.tmpl": ""})
	secret := filepath.Join(filepath.Dir(linked), "secret")
	os.WriteFile(secret, []byte("{{ .SECRET }}"), 0o644)
	if err := os.MkdirAll(filepath.Join(linked, "site"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(linked, "site/sw1.tmpl")); err != nil {
		t.Fatal(err)
	}
	if sev, text := siteSaid(t, g, builder.GateSpec{Dir: linked, Changed: []string{"site.yaml"}}); sev != store.SevError || strings.Contains(text, "SECRET") || !strings.Contains(text, "no link is followed") {
		t.Errorf("%q %s", sev, text)
	}
}

// The same in the real sandbox: the program finds itself there, reads the tree, and follows no link out of it.
func TestTheDesignIsCheckedInTheSandbox(t *testing.T) {
	if _, err := exec.LookPath("bwrap"); err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal("no bubblewrap in CI")
		}
		t.Skip("no bubblewrap")
	}
	_, export := siteGate(t)
	good := export("good")
	root := filepath.Dir(good)
	g := &Gate{Runner: &sandbox.Bwrap{Roots: []string{root}, Scope: true}, Scratch: filepath.Join(root, "scratch"), Timeout: time.Minute}
	if got, err := g.siteOf(t.Context(), good); err != nil || len(got) != 0 {
		t.Fatalf("a good design: %+v, %v", got, err)
	}
	if got, err := g.siteOf(t.Context(), export("bad", tree{"site.yaml": siteBad})); err != nil || len(got) != 1 || got[0].ID != siteBroken || got[0].Line != 3 {
		t.Errorf("a broken one: %+v, %v", got, err)
	}
	link := export("link", tree{"site/sw1.tmpl": ""})
	if err := os.MkdirAll(filepath.Join(link, "site"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/etc/passwd", filepath.Join(link, "site", "sw1.tmpl")); err != nil {
		t.Fatal(err)
	}
	if got, err := g.siteOf(t.Context(), link); err != nil || len(got) == 0 || got[0].ID != siteBroken || !strings.Contains(got[0].Message, "link") {
		t.Errorf("a link: %+v, %v", got, err)
	}
}
