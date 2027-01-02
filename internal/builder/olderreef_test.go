package builder

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/joyautomation/reef/internal/api"
	"github.com/joyautomation/reef/internal/store"
	"github.com/joyautomation/reef/internal/system"
)

const (
	oldReef    = " runs an older Reef and restarts all its units for this change, all at once. Update Reef there first."
	silentReef = ", as no report says it. An older one restarts all its units for this change, all at once. Update Reef there first."
)

// olderIn are the flags of a request about instances with an older Reef.
func olderIn(r store.Request) (out []string) {
	for _, f := range r.Flags {
		if f.Kind == store.FlagOlderReef {
			out = append(out, string(f.Severity)+": "+f.Detail)
		}
	}
	return out
}

// An instance that restarts everything for a change of the design, or may, is on the card. The builder itself, one
// that is known to have the newer Reef and one that the change adds aren't, and nobody is for any other change.
func TestAnOlderReefIsFlagged(t *testing.T) {
	with := func(names ...string) *system.System {
		s := &system.System{Version: 1}
		for _, n := range names {
			s.Instances = append(s.Instances, system.Instance{Name: n})
		}
		return s
	}
	var many []string
	for i := range 300 {
		many = append(many, fmt.Sprintf("b%d-%s", i, strings.Repeat("x", 40)))
	}
	says := func(old, silent []string) func([]string) ([]string, []string) {
		return func(names []string) (o, s []string) {
			for _, n := range names {
				if slices.Contains(old, n) {
					o = append(o, n)
				}
				if slices.Contains(silent, n) {
					s = append(s, n)
				}
			}
			return o, s
		}
	}
	site := []string{"units/lift/x", "site.yaml"}
	for name, c := range map[string]struct {
		was, is  *system.System
		changed  []string
		noDesign func([]string) ([]string, []string)
		want     string
	}{
		"an older one":              {with("a", "b"), with("a", "b"), site, says([]string{"b"}, nil), "b" + oldReef},
		"one that knows it":         {with("a", "b"), with("a", "b"), site, says(nil, nil), ""},
		"a silent one":              {with("a", "b"), with("a", "b"), site, says(nil, []string{"b"}), "Reef doesn't know which version runs on b" + silentReef},
		"no reports at all":         {with("a", "b", "c"), with("a", "b", "c"), site, nil, "Reef doesn't know which version runs on b, c" + silentReef},
		"one of each":               {with("a", "b", "c", "d"), with("a", "b", "c", "d"), site, says([]string{"b"}, []string{"d"}), "b" + oldReef + " Reef doesn't know which version runs on d" + silentReef},
		"two older ones":            {with("a", "b", "c"), with("a", "b", "c"), site, says([]string{"b", "c"}, nil), "b, c run an older Reef and restart all their units for this change"},
		"the builder alone":         {with("a"), with("a"), site, nil, ""},
		"the builder isn't counted": {with("a", "b"), with("a", "b"), site, says([]string{"a"}, []string{"a"}), ""},
		"no design file":            {with("a", "b"), with("a", "b"), []string{"system.yaml", "units/b/site.yaml", "Site.yaml", "site"}, nil, ""},
		"tests.yaml":                {with("a", "b"), with("a", "b"), []string{"tests.yaml"}, says([]string{"b"}, nil), "b" + oldReef},
		"a file in site/":           {with("a", "b"), with("a", "b"), []string{"site/a.cfg"}, says([]string{"b"}, nil), "b" + oldReef},
		"approvers.yaml":            {with("a", "b"), with("a", "b"), []string{"approvers.yaml"}, says([]string{"b"}, nil), "b" + oldReef},
		"one that this adds":        {with("a", "b"), with("a", "b", "c"), site, says([]string{"b"}, []string{"c"}), "b" + oldReef},
		"one that this takes off":   {with("a", "b"), with("a"), site, nil, ""},
		"no system.yaml before":     {nil, with("a", "b"), site, nil, "Reef doesn't know which version runs on b" + silentReef},
		"none that can be read now": {with("a", "b"), nil, site, says([]string{"b"}, nil), "b" + oldReef},
		"none at all":               {nil, nil, site, nil, ""},
		"many":                      {with(many...), with(many...), site, says(many[:150], many[150:]), " and 149 more run"},
	} {
		b := &Builder{Instance: "a", NoDesign: c.noDesign, System: func(commit string) (*system.System, error) {
			s := c.is
			if commit == "was" {
				s = c.was
			}
			if s == nil {
				return nil, errors.New("no")
			}
			return s, nil
		}}
		f, err := b.olderReef(context.Background(), "was", "is", c.changed)
		if err != nil || (f != nil) != (c.want != "") || f != nil && (!strings.Contains(f.Detail, c.want) || f.Severity != store.Red || f.Kind != store.FlagOlderReef) {
			t.Errorf("%s: %+v %v", name, f, err)
		}
		if f != nil && (len(f.Detail) > 480 || Words(f.Detail, false) != f.Detail) {
			t.Errorf("%s: %d bytes: %s", name, len(f.Detail), f.Detail)
		}
		if f != nil && name != "many" && name != "two older ones" && f.Detail != c.want {
			t.Errorf("%s: %q", name, f.Detail)
		}
	}
	b := &Builder{Instance: "a", System: func(string) (*system.System, error) { return nil, context.Canceled }}
	ctx, end := context.WithCancel(context.Background())
	end()
	if _, err := b.olderReef(ctx, "was", "is", site); err == nil {
		t.Error("an end is no answer")
	}
}

// The flag stays on the card over a rebase and asks for no second approval, unless it names others than the reviewer
// saw. A revert has it too and goes through.
func TestAnOlderReefStaysOnTheCardAndStopsNoRevert(t *testing.T) {
	for name, c := range map[string]struct {
		then  string // who has an older Reef by the time of the rebase
		again bool
	}{"the same": {"b", false}, "updated meanwhile": {"", false}, "another one": {"c", true}} {
		e, s := svcSetup(t, "echo '# more' >> site.yaml\necho '@cost 0.10'\n")
		e.ws.commitOnMain(map[string]string{"site.yaml": claimsSite})
		old := "b"
		e.b.Instance = "a"
		e.b.System = func(string) (*system.System, error) { return parsed(t, "{unit: lift, on: a}"), nil }
		e.b.NoDesign = func(names []string) (o, _ []string) {
			if !slices.Equal(names, []string{"b", "c"}) {
				t.Errorf("asked for %v", names)
			}
			if old != "" {
				o = []string{old}
			}
			return o, nil
		}
		id := e.create("draw it", "")
		e.step()
		if got := olderIn(e.want(id, store.Review)); !slices.Equal(got, []string{"red: b" + oldReef}) {
			t.Fatalf("%s: %q", name, got)
		}
		e.ws.commitOnMain(map[string]string{"units/lift/tests/main.test.st": "TEST 2\n"})
		if err := e.approve(id); err != nil {
			t.Fatal(err)
		}
		old = c.then
		e.steps()
		var want []string
		if c.then != "" {
			want = []string{"red: " + c.then + oldReef}
		}
		state := store.Applied
		if c.again {
			state = store.Review
		}
		r := e.want(id, state)
		if r.Latest().Kind != store.RoundRebase || !slices.Equal(olderIn(r), want) || hasFlag(r, store.FlagRebaseMoved) != c.again {
			t.Errorf("%s: after the rebase: %s %+v", name, r.Latest().Kind, r.Flags)
		}
		if name != "the same" {
			continue
		}
		made, err := s.Revert(e.ctx, front, id, api.RevertBody{})
		if err != nil {
			t.Fatal(err)
		}
		e.steps()
		if got := olderIn(e.want(string(made.ID), store.Review)); !slices.Equal(got, want) {
			t.Errorf("the revert: %q", got)
		}
		e.ws.commitOnMain(map[string]string{"units/lift/tests/main.test.st": "TEST 3\n"})
		if err := e.approve(string(made.ID)); err != nil {
			t.Fatal(err)
		}
		e.steps()
		if r := e.want(string(made.ID), store.Applied); r.Latest().Kind != store.RoundRebase || !slices.Equal(olderIn(r), want) {
			t.Errorf("the revert after a rebase: %+v", r.Flags)
		}
	}
}
