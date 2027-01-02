package builder

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/joyautomation/reef/internal/api"
	"github.com/joyautomation/reef/internal/store"
)

// What a person set stays when an agent's round writes another number, and the agent's is kept as its proposal.
func TestValuesOnTopOfTheAgentsRound(t *testing.T) {
	e, s, id, put := valuesEnv(t)
	mustSet(t, e, s, id, levelSP, "62.5", high, "9s")
	version := e.get(id).ValuesVersion
	put(in("50.0", "55.0", "name: tank", "name: tank # the agent's"))
	e.comment(id, "55 is better")
	e.step()
	r := e.want(id, store.Review)
	l := r.Latest()
	if len(r.Rounds) != 2 || l.Kind != store.RoundComment || l.Agent == ReefAgent || r.ValuesVersion != version {
		t.Fatalf("%+v", r.Rounds)
	}
	if got := e.manifest(id); got != in("50.0", "62.5", "name: tank", "name: tank # the agent's", "5s", "9s") {
		t.Fatal(got)
	}
	if c := e.ws.commits[l.Commit]; l.Tree != treeOf(c.files) || e.ws.file(c.parent, "units/tank/nautilus.yaml") != in("50.0", "55.0", "name: tank", "name: tank # the agent's") {
		t.Error("the agent's own change is no commit")
	}
	v := valueOf(list(t, e, s, id), levelSP)
	if v.Proposed != "55.0" || v.Set.Open || v.Set.Value != "62.5" || v.Set.Was != "55.0" {
		t.Errorf("%+v %+v", v, v.Set)
	}
	if v := valueOf(list(t, e, s, id), high); v.Proposed != "" || v.Set.Open || v.Set.Was != "5s" {
		t.Errorf("one that the agent left: %+v %+v", v, v.Set)
	}
	// A round that says theirs leaves the proposal, as nobody answered it.
	put(in("50.0", "62.50", "5s", "9000ms"))
	e.comment(id, "go on")
	e.step()
	l2 := list(t, e, s, id)
	if v := valueOf(l2, levelSP); v.Proposed != "55.0" || v.Set.Open || v.Now != "62.5" {
		t.Errorf("%+v %+v", v, v.Set)
	}
	if v := valueOf(l2, high); v.Proposed != "" || v.Set.Open {
		t.Errorf("another way to write theirs is no proposal: %+v", v)
	}
	if err := approves(e, s, id); err != nil {
		t.Fatal(err)
	}
	if vs := e.get(id).Decision.Values; len(vs) != 2 || vs[1].Value != "62.5" || vs[1].Was.Value != "55.0" || vs[1].Agent != "55.0" {
		t.Errorf("%+v", vs)
	}
}

func TestTakingWhatTheAgentProposes(t *testing.T) {
	e, s, id, put := valuesEnv(t)
	mustSet(t, e, s, id, levelSP, "62.5")
	puts(t, e, s, id)
	put(tankYAML) // the number from before, in place of theirs that the change has: that is the agent's word too
	e.comment(id, "as it was")
	e.step()
	if v := valueOf(list(t, e, s, id), levelSP); v.Proposed != "50.0" || v.Set.Open || e.manifest(id) != in("50.0", "62.5") {
		t.Fatalf("%+v %+v", v, v.Set)
	}
	if v := valueOf(mustSet(t, e, s, id, levelSP, "50.0"), levelSP); v.Proposed != "" || !v.Set.Open || v.Set.Value != "50.0" {
		t.Errorf("%+v %+v", v, v.Set)
	}
	puts(t, e, s, id)
	if v := valueOf(list(t, e, s, id), levelSP); v.Proposed != "" || v.Set.Open || e.manifest(id) != tankYAML {
		t.Errorf("%+v %+v", v, v.Set)
	}
}

// Their own limits hold as the start value does, also where the agent's would leave it out.
func TestTheirLimitsOnTopOfTheAgents(t *testing.T) {
	e, s, id, put := valuesEnv(t)
	mustSet(t, e, s, id, levelMax, "80", levelSP, "65")
	put(in("50.0", "85.0", "max: 100", "max: 90"))
	e.comment(id, "higher")
	e.step()
	l := list(t, e, s, id)
	if e.manifest(id) != in("50.0", "65.0", "max: 100", "max: 80") || len(l.Aside) != 0 {
		t.Fatalf("%s %+v", e.manifest(id), l.Aside)
	}
	if a, b := valueOf(l, levelSP), valueOf(l, levelMax); a.Proposed != "85.0" || b.Proposed != "90" {
		t.Errorf("%+v %+v", a, b)
	}
}

// A round that was paid never fails because of their values: its change goes on without, and the approval waits.
func TestValuesThatCantGoOnTop(t *testing.T) {
	e, s, id, put := valuesEnv(t)
	mustSet(t, e, s, id, levelSP, "62.5")
	puts(t, e, s, id)
	put(in("50.0", "55.0"))
	e.comment(id, "55")
	ws := &afterReplace{Workspace: e.ws, err: errors.New("no room")}
	e.b.WS = ws
	e.step()
	e.b.WS = e.ws
	r := e.want(id, store.Review)
	if ws.calls != 1 || len(r.Rounds) != 3 || e.manifest(id) != in("50.0", "55.0") || !slices.Contains(e.ws.back, id+" "+lastCommit(r)) {
		t.Fatalf("%d %+v %q", ws.calls, r.Rounds, e.ws.back)
	}
	if v := valueOf(list(t, e, s, id), levelSP); v.Proposed != "55.0" || !v.Set.Open || v.Set.Was != "55.0" {
		t.Errorf("%+v %+v", v, v.Set)
	}
	if err := approves(e, s, id); code(err) != api.CodeWrongState {
		t.Errorf("an approval past it: %v", err)
	}
	puts(t, e, s, id)
	if v := valueOf(list(t, e, s, id), levelSP); v.Proposed != "55.0" || v.Set.Open || e.manifest(id) != in("50.0", "62.5") {
		t.Errorf("%+v %+v", v, v.Set)
	}
}

// The same with one that is theirs no more: nothing holds the approval up then, and no agent is told of it.
func TestTakenBackAndNotOnTop(t *testing.T) {
	for _, before := range []bool{true, false} {
		e, s, id, put := valuesEnv(t)
		mustSet(t, e, s, id, levelSP, "62.5")
		puts(t, e, s, id)
		if before {
			mustSet(t, e, s, id, levelSP, "null")
		}
		put(in("50.0", "55.0"))
		e.comment(id, "55")
		e.b.WS = &afterReplace{Workspace: e.ws, err: errors.New("no room")}
		e.step()
		e.b.WS = e.ws
		r := e.want(id, store.Review)
		if !before {
			mustSet(t, e, s, id, levelSP, "null")
			if r = e.get(id); len(r.Values) != 0 {
				t.Errorf("%+v", r.Values)
			}
		}
		if kept, err := e.b.keptValues(e.ctx, r); err != nil || len(kept) != 0 || valueOf(list(t, e, s, id), levelSP).Set != nil {
			t.Errorf("before %v: %+v %v", before, kept, err)
		}
		if err := approves(e, s, id); err != nil || e.manifest(id) != in("50.0", "55.0") {
			t.Errorf("before %v: %v", before, err)
		}
	}
}

func TestACutWhileValuesGoOnTop(t *testing.T) {
	e, s, id, put := valuesEnv(t)
	mustSet(t, e, s, id, levelSP, "62.5")
	put(in("50.0", "55.0"))
	e.comment(id, "55")
	e.upload()
	paid := spent(e.get(id))
	ctx, cancel := context.WithCancel(e.ctx)
	e.b.WS = &afterReplace{Workspace: e.ws, do: cancel}
	if _, err := e.b.Step(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("step: %v", err)
	}
	e.b.WS = e.ws
	if r := e.want(id, store.Working); r.Latest().Commit != "" || r.Values[0].Agent != "" {
		t.Errorf("%+v", r)
	}
	e.restarted()
	e.steps()
	r := e.want(id, store.Review)
	if len(r.Rounds) != 2 || spent(r) != paid || e.manifest(id) != in("50.0", "62.5") || r.Values[0].Agent != "55.0" {
		t.Errorf("%+v %+v", r.Rounds, r.Values)
	}
}

func TestAValueSetWhileTheirsGoOnTop(t *testing.T) {
	for _, c := range []struct{ to, value string }{{"70", "70.0"}, {"null", "55.0"}} {
		e, s, id, put := valuesEnv(t)
		mustSet(t, e, s, id, levelSP, "62.5")
		puts(t, e, s, id)
		put(in("50.0", "55.0"))
		e.comment(id, "55")
		e.b.WS = &afterReplace{Workspace: e.ws, do: func() { mustSet(t, e, s, id, levelSP, c.to) }}
		e.step()
		e.b.WS = e.ws
		e.want(id, store.Review)
		if v := valueOf(list(t, e, s, id), levelSP); e.manifest(id) != in("50.0", "62.5") || v.Set.Value != c.value || !v.Set.Open || v.Set.Was != "55.0" {
			t.Errorf("%s: %+v %+v", c.to, v, v.Set)
		}
		if err := approves(e, s, id); code(err) != api.CodeWrongState {
			t.Errorf("%s: an approval past it: %v", c.to, err)
		}
		puts(t, e, s, id)
		if e.manifest(id) != in("50.0", c.value) {
			t.Errorf("%s: %s", c.to, e.manifest(id))
		}
		if err := approves(e, s, id); err != nil {
			t.Errorf("%s: %v", c.to, err)
		}
	}
}

// One that is on its way back goes back with the agent's round, or is settled by the agent's own number.
func TestTakenBackBeforeTheAgentsRound(t *testing.T) {
	for agents, want := range map[string]string{"62.5": "50.0", "55.0": "55.0"} {
		e, s, id, put := valuesEnv(t)
		mustSet(t, e, s, id, levelSP, "62.5")
		puts(t, e, s, id)
		mustSet(t, e, s, id, levelSP, "null")
		put(in("50.0", agents))
		e.comment(id, "go on")
		e.step()
		if r := e.want(id, store.Review); e.manifest(id) != in("50.0", want) || len(r.Values) != 0 {
			t.Errorf("%s: %s %+v", agents, e.manifest(id), r.Values)
		}
		if err := approves(e, s, id); err != nil {
			t.Errorf("%s: %v", agents, err)
		}
	}
}

// The round for the drawing can be taken out again with its commit. So it leaves their values as the change before
// has them: one that they took back meanwhile is still open then, whichever of the two is shown.
func TestTheirValuesInARoundForTheDrawing(t *testing.T) {
	for end, state := range map[string]string{"true": store.DrawingTaken, "touch units/lift/FAIL": store.DrawingDropped} {
		src := filepath.Join(t.TempDir(), "nautilus.yaml")
		put := func(m string) {
			if err := os.WriteFile(src, []byte(m), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		put(tankYAML)
		e, s := svcSetup(t, "case \"$BRIEF\" in "+forIt+")\nrm "+warnFile+"; sed -i 's/init: 62.5/init: 55.0/' units/lift/nautilus.yaml; "+end+"\n;;\n*)\n"+
			drawBad+"cp '"+src+"' units/lift/nautilus.yaml\n;;\nesac\necho '@cost 0.10'; echo '## Summary'; echo 'the change'\n")
		e.gate.says = func(g GateSpec) []store.GateStep { return drawSteps(g.Dir) }
		id := e.create("draw a pump", "lift")
		e.step()
		e.want(id, store.Review)
		set := func(to *string) {
			t.Helper()
			l := list(t, e, s, id)
			if _, err := s.SetValues(e.ctx, front, id, api.ValuesBody{Unit: "lift", Commit: l.Commit, Version: l.Version, Set: map[string]*string{levelSP: to}}); err != nil {
				t.Fatal(err)
			}
		}
		set(text("62.5"))
		e.comment(id, "go on")
		back := false
		e.gate.says = func(g GateSpec) []store.GateStep {
			if !back && !g.Look {
				back = true
				set(nil) // in the checks before the round for the drawing
			}
			return drawSteps(g.Dir)
		}
		e.step()
		r := e.want(id, store.Review)
		if !slices.ContainsFunc(r.Rounds, func(x store.Round) bool {
			return x.Kind == store.RoundComment && x.Drawing != nil && x.Drawing.State == state
		}) {
			t.Fatalf("%s: %+v", state, r.Rounds)
		}
		if f := e.ws.file(lastCommit(r), "units/lift/nautilus.yaml"); f != in("50.0", "62.5") {
			t.Errorf("%s: %s", state, f)
		}
		if v := valueOf(list(t, e, s, id), levelSP); v.Set == nil || !v.Set.Back || !v.Set.Open || v.Set.Value != "50.0" {
			t.Errorf("%s: %+v %+v", state, v, v.Set)
		}
		if err := approves(e, s, id); code(err) != api.CodeWrongState {
			t.Errorf("%s: an approval with a number that they took back: %v", state, err)
		}
	}
}

// A round that only asks makes no change, so nothing goes on top of one.
func TestNoValuesOnTopOfQuestions(t *testing.T) {
	e, s := svcSetup(t, "case \"$BRIEF\" in *'go on'*) printf '1. Which level?\\n' > QUESTIONS.md ;;\n*) mkdir -p units/tank; cat > units/tank/nautilus.yaml <<'X'\n"+tankYAML+"X\n;;\nesac\necho '@cost 0.10'; echo '## Summary'; echo Done.\n")
	id := e.create("a tank", "")
	e.step()
	e.want(id, store.Review)
	mustSet(t, e, s, id, levelSP, "62.5")
	e.comment(id, "go on")
	ws := &afterReplace{Workspace: e.ws, do: func() {}}
	e.b.WS = ws
	e.step()
	if r := e.want(id, store.Questions); ws.calls != 0 || r.Latest().Commit != "" || e.manifest(id) != tankYAML {
		t.Errorf("%d %+v", ws.calls, r.Latest())
	}
	if v := valueOf(list(t, e, s, id), levelSP); !v.Set.Open {
		t.Errorf("%+v", v.Set)
	}
}

// After a conflict the agent makes the change again on main. Units that main got meanwhile aren't the change's.
func TestValuesOnTopAfterAConflict(t *testing.T) {
	e, s, id, put := valuesEnv(t)
	mustSet(t, e, s, id, levelSP, "62.5")
	puts(t, e, s, id)
	e.ws.commitOnMain(map[string]string{"units/tank/nautilus.yaml": "name: other\n", "units/more/nautilus.yaml": tankYAML})
	if err := approves(e, s, id); err != nil {
		t.Fatal(err)
	}
	e.step()
	if r := e.want(id, store.Queued); r.NextRound != store.RoundRebase || r.Conflict == "" {
		t.Fatalf("%+v", r)
	}
	put(strings.Replace(tankYAML, "name: tank", "name: both", 1))
	e.step()
	r := e.want(id, store.Review)
	if head, _ := e.ws.Head(e.ctx); r.Base != head || r.Conflict != "" || r.ConflictBase != "" || e.manifest(id) != in("50.0", "62.5", "name: tank", "name: both") {
		t.Fatalf("%s %+v", e.manifest(id), r.Latest())
	}
	if l := list(t, e, s, id); !slices.Equal(l.Units, []string{"tank"}) || valueOf(l, levelSP).Set.Open {
		t.Errorf("%+v", l)
	}
	if err := approves(e, s, id); err != nil {
		t.Error(err)
	}
}

// The agent leaves the unit as main has it now: the change doesn't touch it any more, so neither does Reef.
func TestNoValuesInAUnitThatIsMainsNow(t *testing.T) {
	e, s, id, put := twoUnits(t)
	mustSet(t, e, s, id, levelSP, "62.5")
	puts(t, e, s, id)
	mains := in("name: tank", "name: main's")
	e.ws.commitOnMain(map[string]string{"units/tank/nautilus.yaml": mains})
	if err := approves(e, s, id); err != nil {
		t.Fatal(err)
	}
	e.step()
	if r := e.want(id, store.Queued); r.Conflict == "" {
		t.Fatalf("%+v", r)
	}
	put(mains)
	e.step()
	e.want(id, store.Review)
	d, err := s.Get(e.ctx, front, id)
	if err != nil || e.manifest(id) != mains || d.ValuesState == nil || d.ValuesState.Open != 0 || len(d.ValuesState.Aside) != 1 {
		t.Errorf("%s %+v %v", e.manifest(id), d.ValuesState, err)
	}
}

func TestSameValue(t *testing.T) {
	for _, c := range []struct {
		a, b string
		same bool
	}{{"65", "65.0", true}, {"5e1", "50", true}, {"90s", "1m30s", true}, {"true", "true", true}, {"true", "false", false}, {"65", "66", false}, {"65", "65s", false}, {"5s", "x", false}, {"", "0", false}} {
		if sameValue(c.a, c.b) != c.same || sameValue(c.b, c.a) != c.same {
			t.Errorf("%q and %q", c.a, c.b)
		}
	}
}

// noGate fails each run with an error of Reef's own, as often as n says.
type noGate struct {
	Gate
	n int
}

func (g *noGate) Run(ctx context.Context, s GateSpec) ([]store.GateStep, error) {
	if g.n > 0 {
		g.n--
		return nil, errors.New("no room")
	}
	return g.Gate.Run(ctx, s)
}

// Checks that can't be run with the values leave the change as it was, and each value as the person wants it.
func TestChecksThatCantRunWithValues(t *testing.T) {
	e, s, id, _ := valuesEnv(t)
	mustSet(t, e, s, id, levelSP, "62.5", levelMax, "90")
	puts(t, e, s, id)
	before := e.get(id)
	mustSet(t, e, s, id, levelSP, "null", levelMax, "80", high, "9s")
	putIn(t, e, s, id)
	gate := e.b.Gate
	e.b.Gate = &noGate{gate, MaxErrors}
	for i := range MaxErrors {
		e.b.Step(e.ctx) //nolint:errcheck // it says what failed
		if i == 0 {
			if e.want(id, store.Gating); e.manifest(id) != in("max: 100", "max: 80", "5s", "9s") {
				t.Fatal(e.manifest(id))
			}
			mustSet(t, e, s, id, high, "null", pump, "4") // meanwhile
		}
	}
	r := e.want(id, store.Review)
	if len(r.Rounds) != 2 || lastCommit(r) != lastCommit(before) || !flagged(r.Flags, store.FlagValuesOut) || len(r.Latest().Gate) == 0 ||
		!slices.Contains(e.ws.back, id+" "+lastCommit(before)) {
		t.Fatalf("%+v %+v", r.Rounds, r.Flags)
	}
	l := list(t, e, s, id)
	if v := valueOf(l, levelSP); v.Set == nil || !v.Set.Back || !v.Set.Open || v.Set.Value != "50.0" {
		t.Errorf("one that was taken back: %+v", v.Set)
	}
	if v := valueOf(l, levelMax); v.Set == nil || v.Set.Value != "80" || !v.Set.Open || v.Set.Was != "100" {
		t.Errorf("another number: %+v", v.Set)
	}
	if v := valueOf(l, pump); v.Set == nil || v.Set.Value != "4" || !v.Set.Open || valueOf(l, high).Set != nil {
		t.Errorf("what was said meanwhile: %+v %+v", v.Set, valueOf(l, high).Set)
	}
	if len(r.Values) != 3 || slices.ContainsFunc(r.Values, func(v store.SetValue) bool { return v.ID == high }) {
		t.Errorf("taken back, and the change never had it: %+v", r.Values)
	}
	if err := approves(e, s, id); code(err) != api.CodeWrongState {
		t.Errorf("%v", err)
	}
	r = puts(t, e, s, id)
	if e.manifest(id) != in("max: 100", "max: 80", "init: 3", "init: 4") || flagged(r.Flags, store.FlagValuesOut) || len(r.Values) != 2 {
		t.Errorf("%s %+v", e.manifest(id), r.Values)
	}
	if d, err := s.Get(e.ctx, front, id); err != nil || d.Rounds[len(d.Rounds)-1].ValuesBack != nil {
		t.Errorf("it is shown: %v", err)
	}
	// Nothing to put in, and then the checks of the change as it was can't run either: their result stands.
	mustSet(t, e, s, id, high, "9s")
	putIn(t, e, s, id)
	mustSet(t, e, s, id, high, "null")
	e.b.Gate = &noGate{gate, MaxErrors}
	for range MaxErrors {
		e.b.Step(e.ctx) //nolint:errcheck // it says what failed
	}
	e.b.Gate = gate
	if r = e.want(id, store.Review); len(r.Rounds) != 3 || len(r.Latest().Gate) == 0 || !flagged(r.Flags, store.FlagValuesOut) {
		t.Errorf("%+v %+v", r.Rounds, r.Flags)
	}
	if err := approves(e, s, id); err != nil {
		t.Error(err)
	}
}

// The same after an agent's round: its own change is checked alone, and isn't lost for the values.
func TestChecksThatCantRunWithValuesOnTop(t *testing.T) {
	e, s, id, put := valuesEnv(t)
	mustSet(t, e, s, id, levelSP, "62.5")
	puts(t, e, s, id)
	put(in("50.0", "55.0"))
	e.comment(id, "55")
	e.upload()
	gate := e.b.Gate
	e.b.Gate = &noGate{gate, MaxErrors}
	for range MaxErrors {
		e.b.Step(e.ctx) //nolint:errcheck // it says what failed
	}
	r := e.want(id, store.Gating)
	if l := r.Latest(); len(r.Rounds) != 3 || l.Tree != treeOf(e.ws.commits[l.Commit].files) || e.manifest(id) != in("50.0", "55.0") {
		t.Fatalf("%+v %s", r.Rounds, e.manifest(id))
	}
	e.steps()
	r = e.want(id, store.Review)
	if v := valueOf(list(t, e, s, id), levelSP); v.Proposed != "55.0" || !v.Set.Open || v.Set.Value != "62.5" || !flagged(r.Flags, store.FlagValuesOut) {
		t.Errorf("%+v %+v", v, v.Set)
	}
	puts(t, e, s, id)
	if err := approves(e, s, id); err != nil || e.manifest(id) != in("50.0", "62.5") {
		t.Errorf("%v %s", err, e.manifest(id))
	}
}

// One that is aside, and the agent kept the number: that goes to main, so the card and the record say it.
func TestAsideButInTheFiles(t *testing.T) {
	e, s, id, put := valuesEnv(t)
	mustSet(t, e, s, id, levelSP, "62.5", high, "9s")
	puts(t, e, s, id)
	put(in("50.0", "62.5", `unit: "%"`, "unit: m", "tag: Level,", "tag: Flow,")) // the delay is the agent's own
	e.comment(id, "in meters")
	e.step()
	e.want(id, store.Review)
	const still = `its unit is "m" now, and it was "%". The change still has 62.5, the number that the person set`
	d, err := s.Get(e.ctx, front, id)
	if err != nil || d.ValuesState.Open != 0 || len(d.ValuesState.Aside) != 2 {
		t.Fatalf("%+v %v", d.ValuesState, err)
	}
	for _, a := range d.ValuesState.Aside {
		if a.ID == levelSP && a.Why != still || a.ID == high && strings.Contains(a.Why, "still") {
			t.Errorf("%+v", a)
		}
	}
	if l := list(t, e, s, id); !slices.ContainsFunc(l.Aside, func(a api.AsideValue) bool { return a.ID == levelSP && a.Why == still }) {
		t.Errorf("%+v", l.Aside)
	}
	if err := approves(e, s, id); err != nil {
		t.Fatal(err)
	}
	if vs := e.get(id).Decision.Values; len(vs) != 1 || vs[0].ID != levelSP || vs[0].Value != "62.5" || vs[0].Aside != still {
		t.Errorf("%+v", vs)
	}
	e.ws.commitOnMain(map[string]string{"units/lift/programs/main.st": "PROGRAM other END_PROGRAM\n"})
	e.step()
	if r := e.want(id, store.Applied); !strings.Contains(string(Record(r)), "The change still has 62.5") {
		t.Error("the record lacks it")
	}
}
