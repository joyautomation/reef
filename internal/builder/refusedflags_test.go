package builder

import (
	"slices"
	"testing"

	"github.com/joyautomation/reef/internal/store"
)

// A protected path that was refused is on the card with its reason after each rebase, and asks for no second approval. A rebase
// that has something else for the reviewer still does.
func TestARefusedProtectedPathOutlastsARebase(t *testing.T) {
	prot := func(x store.Request) (out []store.Flag) {
		for _, f := range x.Flags {
			if f.Kind == store.FlagProtected {
				out = append(out, f)
			}
		}
		return out
	}
	lift, ci := "units/lift/tests/t.st", ".github/workflows/x.yml"
	for name, c := range map[string]struct {
		refused []string
		changed []string // what the request changes, at first
		then    []string // and after the rebase
		n       int      // flags of protected paths at the end
		again   bool
	}{
		"approvers.yaml":              {[]string{"approvers.yaml"}, []string{lift}, []string{lift}, 1, false},
		"the CI config":               {[]string{ci}, []string{lift}, []string{lift}, 1, false},
		"both":                        {[]string{ci, "approvers.yaml"}, []string{lift}, []string{lift}, 2, false},
		"beside one in the change":    {[]string{ci}, []string{lift, "AGENTS.md"}, []string{lift, "AGENTS.md"}, 2, false},
		"one in the change is new":    {[]string{ci}, []string{lift}, []string{lift, "AGENTS.md"}, 2, true},
		"one in the change is gone":   {[]string{ci}, []string{lift, "AGENTS.md"}, []string{lift}, 1, true},
		"another path":                {[]string{"approvers.yaml"}, []string{lift}, []string{lift, "units/lift/x.st"}, 1, true},
		"none was refused, as before": {nil, []string{lift, "AGENTS.md"}, []string{lift, "AGENTS.md"}, 1, false},
		"a path that isn't protected": {[]string{"a-link"}, []string{lift}, []string{lift}, 0, false},
	} {
		var ing Ingested
		for _, p := range c.refused {
			ing.Refused = append(ing.Refused, Refusal{Path: p, Why: "no"})
		}
		x := store.Request{Rounds: []store.Round{{N: 1}}}
		x.Flags = Flags(x, c.changed, ing, store.Round{}, nil)
		first := prot(x)
		for n := 2; n < 4; n++ {
			x.Decision = &store.Decision{Round: n - 1}
			round := store.Round{N: n, Kind: store.RoundRebase}
			x.Rounds = append(x.Rounds, round)
			seen := c.changed
			if n > 2 {
				seen = c.then
			}
			x.Flags = rebaseFlags(x, c.then, nil, nil, nil, nil, "", nil, round, seen)
			if got := flagged(x.Flags, store.FlagRebaseMoved); got != (c.again && n == 2) {
				t.Errorf("%s: rebase %d: looked at again: %v: %+v", name, n-1, got, x.Flags)
			}
			if got := prot(x); len(got) != c.n {
				t.Errorf("%s: rebase %d: %+v", name, n-1, got)
			}
			for _, f := range first {
				if ofRefusal(f) && !slices.ContainsFunc(x.Flags, func(g store.Flag) bool {
					return g.Kind == f.Kind && g.Severity == store.Red && g.Detail == f.Detail && slices.Equal(g.Paths, f.Paths)
				}) {
					t.Errorf("%s: rebase %d: lost %+v", name, n-1, f)
				}
			}
		}
	}
}
