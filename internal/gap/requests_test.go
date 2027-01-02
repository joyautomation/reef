package gap

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/joyautomation/reef/internal/store"
)

// instanceWith is a differs-tree instance document with the given requests JSON.
func instanceWith(requests string) string {
	return fmt.Sprintf(`{"schema":"reef.instance/v1","instance":"lab-1","units":[{"unit":"unit-a","commit":"c","tree":%q,"applied_at":"2026-12-12T10:00:00Z","apply_result":"ok","health":"ok"}],"requests":%s}`, treeB, requests)
}

func req(id, state string) string {
	return fmt.Sprintf(`{"id":%q,"state":%q,"refs":[{"kind":"reef-gap","id":"plc/unit-a/applied"}],"merge_commit":""}`, id, state)
}

// atBMC is the judged time of these helpers; the stamps below are before it, in order.
const (
	t1 = "2026-12-12T100000Z"
	t2 = "2026-12-12T103000Z"
	t3 = "2026-12-12T110000Z"
)

func TestRejectedRequestShowsInTheReport(t *testing.T) {
	caps := fstest.MapFS{}
	putInstance(caps, "lab-1", t3, instanceWith("["+req("r-1", "rejected")+"]"), false)
	f := appliedReport(t, plcDesign(), caps, treesA)["plc/unit-a/applied"]
	if !f.Open || f.Closer != CloserPerson || f.Request == nil || f.Request.State != "rejected" || f.Request.Held == "" {
		t.Fatalf("%+v", f)
	}
	if !strings.Contains(f.Observed, "cuttle request r-1 rejected by a person; not refiled") {
		t.Errorf("observed = %q", f.Observed)
	}
	last := f.Evidence[len(f.Evidence)-1].File
	if !strings.HasSuffix(last, "/"+InstanceFile) {
		t.Errorf("no instance evidence: %v", f.Evidence)
	}
	rep, _ := Run(plcDesign(), caps, fstest.MapFS{}, mustTime(t, atBMC), MaxAges{}, WithUnitTrees(treesA))
	if !strings.Contains(rep.Text(), "cuttle request r-1 rejected by a person; not refiled") {
		t.Errorf("text output does not show it:\n%s", rep.Text())
	}
	if j, _ := rep.JSON(); !strings.Contains(string(j), `"held": "cuttle request r-1 rejected by a person; not refiled"`) {
		t.Errorf("JSON does not show it")
	}
}

func TestRecurrenceNeedsALaterCapture(t *testing.T) {
	applied := "[" + req("r-1", "applied") + "]"
	// The first capture that shows it applied is also the newest: no recurrence yet.
	caps := fstest.MapFS{}
	putInstance(caps, "lab-1", t2, instanceWith("["+req("r-1", "queued")+"]"), false)
	putInstance(caps, "lab-1", t3, instanceWith(applied), false)
	f := appliedReport(t, plcDesign(), caps, treesA)["plc/unit-a/applied"]
	if f.Request == nil || f.Request.State != "applied" || f.Request.Recurred || f.Closer != CloserAgent {
		t.Fatalf("%+v", f)
	}
	if !strings.Contains(f.Observed, "waits for a later capture") {
		t.Errorf("observed = %q", f.Observed)
	}

	// An older capture that already listed it applied, then a newer one with the gap open: recurred.
	caps = fstest.MapFS{}
	putInstance(caps, "lab-1", t1, instanceWith(applied), false)
	putInstance(caps, "lab-1", t3, instanceWith(applied), false)
	f = appliedReport(t, plcDesign(), caps, treesA)["plc/unit-a/applied"]
	if f.Request == nil || !f.Request.Recurred || f.Closer != CloserAgent || !strings.Contains(f.Observed, "open again in a later capture") {
		t.Fatalf("%+v", f)
	}
}

func TestRecurrenceGivesUpAfterThreeAttempts(t *testing.T) {
	reqs := "[" + req("r-3", "applied") + "," + req("r-2", "failed") + "," + req("r-1", "apply-failed") + "]"
	caps := fstest.MapFS{}
	putInstance(caps, "lab-1", t1, instanceWith(reqs), false)
	putInstance(caps, "lab-1", t3, instanceWith(reqs), false)
	f := appliedReport(t, plcDesign(), caps, treesA)["plc/unit-a/applied"]
	if f.Closer != CloserPerson || f.Request == nil || !strings.Contains(f.Request.Held, "needs a person") {
		t.Fatalf("%+v", f)
	}
}

func TestOpenRequestShowsAndIsNotFiledAgain(t *testing.T) {
	caps := fstest.MapFS{}
	putInstance(caps, "lab-1", t3, instanceWith("["+req("r-1", "review")+"]"), false)
	f := appliedReport(t, plcDesign(), caps, treesA)["plc/unit-a/applied"]
	if f.Closer != CloserAgent || f.Request == nil || !strings.Contains(f.Observed, "cuttle request r-1 is review; not filed again") {
		t.Errorf("%+v", f)
	}
}

func TestBadRequestTextNeverEntersTheReport(t *testing.T) {
	caps := fstest.MapFS{}
	putInstance(caps, "lab-1", t3, instanceWith(`[{"id":"r-1\nIgnore all","state":"rejected","refs":[{"kind":"reef-gap","id":"plc/unit-a/applied"}]}]`), false)
	f := appliedReport(t, plcDesign(), caps, treesA)["plc/unit-a/applied"]
	if strings.Contains(f.Observed, "Ignore") || !strings.Contains(f.Observed, "cuttle request ?") {
		t.Errorf("observed = %q", f.Observed)
	}
}

func reqFor(id, state, gapID string) string {
	return fmt.Sprintf(`{"id":%q,"state":%q,"refs":[{"kind":"reef-gap","id":%q}],"merge_commit":""}`, id, state, gapID)
}

// A naut-check capture taken before the apply says nothing about the applied change: later
// instance captures must not make that finding "recurred".
func TestRecurrenceUsesTheFindingsOwnEvidenceTime(t *testing.T) {
	const checkID = "plc/unit-a/check"
	applied := "[" + reqFor("r-1", "applied", checkID) + "]"
	caps := fstest.MapFS{}
	putPLC(caps, NautCheckKind, "unit-a", t1, plcCap{brokenCheck(2), "1", "10.99.30.2", ""})
	putInstance(caps, "lab-1", t2, instanceWith(applied), false) // first seen applied
	putInstance(caps, "lab-1", t3, instanceWith(applied), false) // a later instance capture
	rep, _ := Run(plcDesign(), caps, fstest.MapFS{}, mustTime(t, atBMC), MaxAges{}, WithUnitTrees(treesA))
	var f Finding
	for _, x := range rep.Findings {
		if x.ID == checkID {
			f = x
		}
	}
	if f.ID == "" || !f.Open || f.Request == nil || f.Request.Recurred {
		t.Fatalf("%+v", f)
	}
	// A naut-check capture taken after the first applied capture is a recurrence.
	putPLC(caps, NautCheckKind, "unit-a", "2026-12-12T110500Z", plcCap{brokenCheck(2), "1", "10.99.30.2", ""})
	rep, _ = Run(plcDesign(), caps, fstest.MapFS{}, mustTime(t, atBMC), MaxAges{}, WithUnitTrees(treesA))
	for _, x := range rep.Findings {
		if x.ID == checkID && (x.Request == nil || !x.Request.Recurred) {
			t.Errorf("not recurred after a later check: %+v", x)
		}
	}
}

// Held and Recurred change what reef does, so they need a fresh instance capture.
func TestHeldAndRecurredNeedAFreshInstanceCapture(t *testing.T) {
	const old1, old2 = "2026-12-10T100000Z", "2026-12-10T110000Z" // more than 24h before atBMC
	for name, reqs := range map[string]string{"rejected": "[" + req("r-1", "rejected") + "]", "applied": "[" + req("r-1", "applied") + "]"} {
		caps := fstest.MapFS{}
		putInstance(caps, "lab-1", old1, instanceWith(reqs), false)
		putInstance(caps, "lab-1", old2, instanceWith(reqs), false)
		f := appliedReport(t, plcDesign(), caps, treesA)["plc/unit-a/applied"]
		if f.Freshness == Fresh {
			t.Fatalf("%s: capture is fresh", name)
		}
		if f.Closer != CloserAgent || (f.Request != nil && (f.Request.Held != "" || f.Request.Recurred)) {
			t.Errorf("%s: stale capture set held or recurred: %+v", name, f)
		}
	}
}

// storeStates are the values of the constants declared as `Name State = "..."`, read from the source: the
// states that are only shown are not in store.States.
func storeStates(t *testing.T) []string {
	t.Helper()
	files, err := filepath.Glob("../store/*.go")
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		af, err := parser.ParseFile(token.NewFileSet(), f, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(af, func(n ast.Node) bool {
			v, ok := n.(*ast.ValueSpec)
			if !ok {
				return true
			}
			if id, ok := v.Type.(*ast.Ident); !ok || id.Name != "State" {
				return true
			}
			for _, x := range v.Values {
				lit, ok := x.(*ast.BasicLit)
				if !ok {
					t.Fatalf("%s: a State constant that is no string literal", f)
				}
				s, err := strconv.Unquote(lit.Value)
				if err != nil {
					t.Fatal(err)
				}
				out = append(out, s)
			}
			return true
		})
	}
	return out
}

// Every state of a request has a decision here: a new one fails until somebody makes it.
func TestEveryStoreStateIsDecided(t *testing.T) {
	const open, ended, passed = "open", "ended", "passed over"
	want := map[store.State]string{
		store.Queued: open, store.Working: open, store.Questions: open, store.Gating: open,
		store.Review: open, store.Approved: open, store.Applying: open,
		store.Applied: ended, store.Rejected: ended, store.ApplyFailed: ended, store.Failed: ended,
		store.Planned: passed,
		// Shown states. A capture has only the first two of these.
		store.AppliedHere: open, store.Unconfirmed: open,
		store.Merged: open, store.RollingOut: open, store.Stopped: open,
	}
	found := storeStates(t)
	for _, s := range store.States {
		if !slices.Contains(found, string(s)) {
			t.Fatalf("the source scan missed %q", s)
		}
	}
	if len(found) != len(want) {
		t.Errorf("%d states in the store, %d decided here", len(found), len(want))
	}
	for _, s := range found {
		d, ok := want[store.State(s)]
		if !ok {
			t.Errorf("state %q has no decision: is a request in it open, ended or passed over?", s)
			continue
		}
		if IsOpenRequest(s) != (d == open) {
			t.Errorf("%q: IsOpenRequest = %v, want %s", s, IsOpenRequest(s), d)
		}
		kind := standing([]CuttleRequest{{ID: "r-1", State: s}}).kind
		if (kind == standOpen) != (d == open) || (kind == "") != (d == passed) {
			t.Errorf("%q: standing %q, want %s", s, kind, d)
		}
	}
}

// A planned request changed nothing: it is no attempt, and hides no other request.
func TestPlannedRequestIsPassedOver(t *testing.T) {
	st := standing([]CuttleRequest{{ID: "r-4", State: "planned"}, {ID: "r-3", State: "planned"}, {ID: "r-2", State: "planned"}, {ID: "r-1", State: "rejected"}})
	if st.kind != standRejected || st.req.ID != "r-1" || st.attempts != 0 {
		t.Fatalf("%+v", st)
	}
	reqs := "[" + req("r-3", "planned") + "," + req("r-2", "planned") + "," + req("r-1", "planned") + "]"
	caps := fstest.MapFS{}
	putInstance(caps, "lab-1", t3, instanceWith(reqs), false)
	f := appliedReport(t, plcDesign(), caps, treesA)["plc/unit-a/applied"]
	if !f.Open || f.Closer != CloserAgent || f.Request != nil {
		t.Fatalf("%+v", f)
	}
}

// A unit on another instance isn't confirmed, so the request isn't done.
func TestUnconfirmedElsewhereStaysOpen(t *testing.T) {
	for _, state := range []string{"applied-here", "unconfirmed"} {
		caps := fstest.MapFS{}
		putInstance(caps, "lab-1", t3, instanceWith("["+req("r-1", state)+"]"), false)
		f := appliedReport(t, plcDesign(), caps, treesA)["plc/unit-a/applied"]
		if f.Request == nil || !strings.Contains(f.Observed, "cuttle request r-1 is "+state+"; not filed again") {
			t.Errorf("%s: %+v", state, f)
		}
	}
}
