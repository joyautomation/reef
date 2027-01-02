package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/reef/internal/api"
	"github.com/joyautomation/reef/internal/store"
)

const siteOfTheRun = `reef: 1
site: {id: x}
places: {p: {kind: site}}
devices:
  sw1: {kind: switch, in: p}
  plc1: {kind: plc, in: p, plc: {addr: 10.20.0.8, cuttle: {instance: b, unit: well}}}
`

// drawsTwice adds a switch to the design, and when that is there a key that no design has.
const drawsTwice = `#!/bin/sh
cat >/dev/null
if grep -q sw2 site.yaml; then
  echo 'nonsense: 1' >>site.yaml
else
  echo '  sw2: {kind: switch, in: p, about: {in: {from: talk, by: Ana, ref: r-1}}}' >>site.yaml
fi
echo '@cost 0.01'
`

// A change of the site design alone is checked, approved and signed like any other. Main has it, the builder runs it and an
// instance that follows fetches it, and no controller of either is another process after it. One that breaks the
// design doesn't come to an approval.
func TestAChangeOfTheDesignRestartsNothing(t *testing.T) {
	agent := filepath.Join(t.TempDir(), "agent")
	if err := os.WriteFile(agent, []byte(drawsTwice), 0o755); err != nil {
		t.Fatal(err)
	}
	addr := fmt.Sprintf("127.0.0.1:%d", freePort(t))
	p := newPairWith(t, followedSystem, []string{"well"}, map[string]string{"site.yaml": siteOfTheRun}, "--fake-agent", agent, "--runner-addr", addr)
	p.reports(addr)
	p.add(true, "b", "b.join")
	p.join()
	_, onB := p.follow()
	waitFor(t, "well to run what is signed first", 60*time.Second, func() bool { return p.edits(onB) == 0 })
	waitFor(t, "lift to run on the builder", 60*time.Second, func() bool { return runningIn(t, p.e2e.state) == 1 })
	before := [2][]string{pidsIn(t, p.e2e.state), pidsIn(t, p.state)}
	if len(before[1]) != 1 {
		t.Fatalf("b runs %v", before[1])
	}
	number := p.status(onB).Follows.Number

	a := p.login(p.origin, p.frontToken)
	waitFor(t, "the builder to hear b", 60*time.Second, func() bool {
		var st api.InstanceStatus
		code, out := a.do("GET", "/_reef/api/instance", "", nil)
		return code == http.StatusOK && json.Unmarshal(out, &st) == nil && len(st.Instances) == 1 && st.Instances[0].Heard == api.HeardNow
	})
	id, d := p.approve(a)
	if slices.ContainsFunc(d.Flags, func(f store.Flag) bool { return f.Kind == store.FlagOlderReef }) {
		t.Errorf("b said that it restarts nothing for this: %+v", d.Flags)
	}
	if !slices.ContainsFunc(d.Flags, func(f store.Flag) bool {
		return f.Kind == store.FlagAgentSays && strings.Contains(f.Detail, `the agent says that "Ana" said this`) && strings.Contains(f.Detail, "devices.sw2.about.in")
	}) {
		t.Errorf("the card: %+v", d.Flags)
	}
	waitFor(t, "b to run the change", 90*time.Second, func() bool {
		s, merge := p.status(onB), a.detail(id).Merge
		return s.Follows.Number > number && len(s.Units) == 1 && merge != "" && s.Units[0].Commit == merge
	})
	waitFor(t, "the builder to be through with it", 90*time.Second, func() bool { d = a.detail(id); return d.Apply != nil && d.Apply.OK })
	if got := gitOut(t, p.server, "show", "main:site.yaml"); !strings.Contains(got, "sw2:") {
		t.Errorf("main on the server: %s", got)
	}
	after := [2][]string{pidsIn(t, p.e2e.state), pidsIn(t, p.state)}
	if !slices.Equal(before[0], after[0]) || !slices.Equal(before[1], after[1]) {
		t.Errorf("the controllers were %v and are %v", before, after)
	}
	if n := p.status(onB).Follows; n.Refused+n.Trouble+n.Waiting != "" {
		t.Errorf("b: %+v", n)
	}

	_, bad := p.fileRequest()
	waitFor(t, "the gate to refuse it", 90*time.Second, func() bool {
		for _, r := range a.detail(bad).Rounds {
			for _, s := range r.Gate {
				for _, x := range s.Diagnostics {
					if x.ID == "site/design" && x.Severity == store.SevError && strings.Contains(x.Message, "nonsense") && x.Line == 8 {
						return !s.OK
					}
				}
			}
		}
		return false
	})
}

// A design that is on main and doesn't load stops nothing but a change of it: a change beside it goes through with a warning,
// and so do the way back from that on the instance that follows, and its revert.
func TestABrokenDesignStopsNoUndo(t *testing.T) {
	agent := filepath.Join(t.TempDir(), "agent")
	if err := os.WriteFile(agent, []byte("#!/bin/sh\ncat >/dev/null\necho '(* edited *)' >>units/well/programs/main.st\necho '# x' >>system.yaml\necho '@cost 0.01'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	p := newPairWith(t, followedSystem, []string{"well"}, map[string]string{"site.yaml": siteOfTheRun + "nonsense: 1\n"}, "--fake-agent", agent)
	p.add(true, "b", "b.join")
	p.join()
	_, onB := p.follow()
	waitFor(t, "well to run what is signed first", 60*time.Second, func() bool { return p.edits(onB) == 0 })
	a := p.login(p.origin, p.frontToken)
	warned := func(id, says string) {
		t.Helper()
		d := a.detail(id)
		for _, s := range d.Rounds[len(d.Rounds)-1].Gate {
			for _, x := range s.Diagnostics {
				if x.ID == "site/design" && x.Severity == store.SevWarning && s.OK && strings.Contains(x.Message, says) {
					return
				}
			}
		}
		t.Errorf("no warning with %q: %+v", says, d.Rounds)
	}

	id, _ := p.approve(a)
	warned(id, "before this change either")
	waitFor(t, "b to run the change, and to offer the way back", 90*time.Second, func() bool { return p.edits(onB) == 1 && p.status(onB).Follows.GoBack != nil })
	left := p.status(onB).Follows.GoBack.Leaves
	p.hold(onB, "go-back", left)
	waitFor(t, "b to be back", 60*time.Second, func() bool { return p.edits(onB) == 0 })
	p.hold(onB, "let-go", left)
	waitFor(t, "b to run the change again", 60*time.Second, func() bool { return p.edits(onB) == 1 })

	waitFor(t, "the builder to be through with it", 90*time.Second, func() bool { d := a.detail(id); return d.Apply != nil && d.Apply.OK })
	st, out := a.do("POST", "/_reef/api/requests/"+id+"/revert", "application/json", strings.NewReader("{}"))
	var made api.CreateResponse
	if st != http.StatusCreated || json.Unmarshal(out, &made) != nil {
		t.Fatalf("revert: %d %s", st, out)
	}
	p.approveID(a, made.ID)
	warned(made.ID, "stops no revert")
	waitFor(t, "b to run the revert", 90*time.Second, func() bool { return p.edits(onB) == 0 })
}
