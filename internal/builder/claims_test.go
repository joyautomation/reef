package builder

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/joyautomation/reef/internal/api"
	"github.com/joyautomation/reef/internal/store"
)

// claimsIn are the flags of a request about what the design claims.
func claimsIn(r store.Request) (out []store.Flag) {
	for _, f := range r.Flags {
		if f.Kind.OfTheDesign() {
			out = append(out, f)
		}
	}
	return out
}

// The sentences, for the card and for an agent, which cuts one at 500 characters. A long list is cut, and its count is there.
func TestWhatTheDesignClaimsIsSaid(t *testing.T) {
	item := func(about string) string { return "devices: {sw1: {in: p, about: {" + about + "}}}\n" }
	var many, odd strings.Builder
	for i := range 300 {
		fmt.Fprintf(&many, "a%d: {from: talk, by: Ana}, ", i)
	}
	fmt.Fprintf(&odd, `"x\e[31m\u202e%s": {from: talk, by: "A\u202e\n%s"}`, strings.Repeat("k", 900), strings.Repeat("n", 5000))
	for name, c := range map[string]struct {
		was, is string
		kind    store.FlagKind
		sev     store.Severity
		want    string
	}{
		"one person":     {item(""), item("in: {from: talk, by: Ana}"), store.FlagAgentSays, store.Amber, `the agent says that "Ana" said this, and Reef has no message or click of theirs for it: "devices.sw1.about.in"`},
		"nobody":         {item(""), item("in: {from: talk}"), store.FlagAgentSays, store.Amber, `the agent says that people said this, and Reef has no message or click of theirs for it: "devices.sw1.about.in" (nobody is named)`},
		"two people":     {item(""), item("in: {from: talk, by: Ana}, kind: {from: talk, by: Bo}"), store.FlagAgentSays, store.Amber, `"devices.sw1.about.in" ("Ana"), "devices.sw1.about.kind" ("Bo")`},
		"many":           {item(""), item(many.String()), store.FlagAgentSays, store.Amber, " more"},
		"odd":            {item(""), item(odd.String()), store.FlagAgentSays, store.Amber, "(cut)"},
		"another value":  {item(""), "devices: {sw1: {in: q, about: {in: {from: talk, by: Ana}}}}\n", store.FlagAgentSays, store.Red, `a value changed, and the agent says that "Ana" said so. Reef has no message or click of theirs for it: "devices.sw1.about.in"`},
		"by nobody":      {item(""), "devices: {sw1: {in: q, about: {in: {from: talk}}}}\n", store.FlagAgentSays, store.Red, `a value changed, and the agent says that people said so. Reef has no message or click of theirs for it: "devices.sw1.about.in" (nobody is named)`},
		"its own words":  {item(""), "devices: {Reef.has.the.click.of.Ana: {in: p, about: {in: {from: talk}}}}\n", store.FlagAgentSays, store.Amber, `: "devices.Reef.has.the.click.of.Ana.about.in" (nobody is named)`},
		"a doubt":        {claimsSite, strings.Replace(claimsSite, `, unverified: "nobody looked"`, "", 1), store.FlagDoubtGone, store.Red, `the design doubts this no longer, and Reef has no person's confirmation of it: "devices.sw1" (unverified)`},
		"a value":        {claimsSite, strings.Replace(claimsSite, "in: p", "in: q", 1), store.FlagValueMoved, store.Red, `a value changed, and the design names no new source for it: "devices.sw1.in"`},
		"a tweak":        {claimsSite, claimsSite + "tweaks: [{id: t, by: person}]\n", store.FlagTweakWider, store.Red, `no message or click of a person's for it: "tweaks.t" (by: person)`},
		"no YAML":        {claimsSite, "a: [", store.FlagClaimsUnread, store.Red, "read the file itself"},
		"no YAML so far": {"a: [", claimsSite, store.FlagClaimsUnread, store.Red, "read the file itself"},
	} {
		got := claimsOf([]byte(c.was), []byte(c.is), []store.Flag{{Kind: store.FlagClaimsUnread, Severity: store.Red, Detail: "read the file itself"}})
		if len(got) != 1 || got[0].Kind != c.kind || got[0].Severity != c.sev || !strings.Contains(got[0].Detail, c.want) {
			t.Errorf("%s: %+v", name, got)
			continue
		}
		if d := got[0].Detail; len(d) > 480 || Words(d, false) != d || strings.ContainsAny(d, "\x1b\u202e\n") {
			t.Errorf("%s: %d bytes: %q", name, len(d), d)
		}
	}
	// Both kinds of a person's word, each with its own count: many that stayed hide none that changed.
	two := claimsOf([]byte(item("")), []byte("devices: {sw1: {in: q, about: {"+many.String()+"in: {from: talk, by: Ana}}}}\n"), nil)
	if len(two) != 2 || two[0].Severity != store.Red || !strings.HasSuffix(two[0].Detail, `for it: "devices.sw1.about.in"`) || two[1].Severity != store.Amber || !strings.Contains(two[1].Detail, " more") {
		t.Errorf("both: %+v", two)
	}
	got := claimsOf([]byte(item("")), []byte(item(many.String())), nil)
	var shown, more int
	if d := got[0].Detail; true {
		shown = strings.Count(d, "devices.sw1.about.a")
		fmt.Sscanf(d[strings.LastIndex(d, " and "):], " and %d more", &more)
	}
	if shown == 0 || shown+more != 300 {
		t.Errorf("%d shown and %d more: %s", shown, more, got[0].Detail)
	}
}

// Reef finds it in the files, whatever the agent says of its change; a rebase has it too, and one after which
// it is about something else is looked at again. Reef's own revert has none.
func TestARequestsCardSaysWhatTheDesignClaims(t *testing.T) {
	e, s := svcSetup(t, "sed -i -e 's/, unverified: .nobody looked.//' site.yaml\necho '@cost 0.10'\n")
	e.ws.commitOnMain(map[string]string{"site.yaml": claimsSite})
	id := e.create("draw it", "")
	e.step()
	r := e.want(id, store.Review)
	if got := claimsIn(r); len(got) != 1 || got[0].Kind != store.FlagDoubtGone || !slices.Equal(got[0].Paths, []string{"site.yaml"}) {
		t.Fatalf("%+v", r.Flags)
	}
	e.ws.commitOnMain(map[string]string{"units/lift/tests/main.test.st": "TEST 2\n"})
	if err := e.approve(id); err != nil {
		t.Fatal(err)
	}
	e.steps()
	r = e.want(id, store.Applied)
	if got := claimsIn(r); r.Latest().Kind != store.RoundRebase || len(got) != 1 || got[0].Kind != store.FlagDoubtGone || hasFlag(r, store.FlagRebaseMoved) {
		t.Errorf("after the rebase: %s %+v", r.Latest().Kind, r.Flags)
	}
	made, err := s.Revert(e.ctx, front, id, api.RevertBody{})
	if err != nil {
		t.Fatal(err)
	}
	e.steps()
	if r := e.get(string(made.ID)); len(r.Rounds) == 0 || len(claimsIn(r)) != 0 {
		t.Errorf("the revert: %+v", r)
	}
	x := store.Request{Rounds: []store.Round{{N: 1}, {N: 2}}, Decision: &store.Decision{Round: 1}}
	flag := func(d string) []store.Flag {
		return []store.Flag{{Kind: store.FlagDoubtGone, Severity: store.Red, Detail: d, Paths: []string{"site.yaml"}}}
	}
	x.Flags = flag("a")
	for d, moved := range map[string]bool{"a": false, "b": true} {
		if got := flagged(rebaseFlags(x, []string{"site.yaml"}, nil, nil, nil, nil, "", flag(d), store.Round{}, []string{"site.yaml"}), store.FlagRebaseMoved); got != moved {
			t.Errorf("%q: looked at again: %v", d, got)
		}
	}
}

// Another file is no design, and a site.yaml that is too large to compare is said.
func TestClaimFlagsReadTheFileAtBothCommits(t *testing.T) {
	e := setup(t, editLift)
	from := e.ws.main
	e.ws.commitOnMain(map[string]string{"site.yaml": "devices: {a: {about: {in: {from: talk, by: Ana}}}}\n"})
	small := e.ws.main
	e.ws.commitOnMain(map[string]string{"site.yaml": strings.Repeat("#", maxDesignFile+1)})
	for name, c := range map[string]struct {
		from, to string
		changed  []string
		want     []store.FlagKind
	}{
		"another file": {from, small, []string{"units/a/site.yaml", "Site.yaml"}, nil},
		"added":        {from, small, []string{"site.yaml"}, []store.FlagKind{store.FlagAgentSays}},
		"taken out":    {small, from, []string{"site.yaml"}, nil},
		"too large":    {small, e.ws.main, []string{"site.yaml"}, []store.FlagKind{store.FlagClaimsUnread}},
	} {
		fl, err := e.b.claimFlags(e.ctx, c.from, c.to, c.changed)
		var got []store.FlagKind
		for _, f := range fl {
			got = append(got, f.Kind)
		}
		if err != nil || !slices.Equal(got, c.want) {
			t.Errorf("%s: %v %v", name, got, err)
		}
	}
	if _, err := e.b.claimFlags(e.ctx, "gone", small, []string{"site.yaml"}); err == nil {
		t.Error("a commit that can't be read is no design without claims")
	}
}
