package manifest

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

const claimsBase = `reef: 1
site: {id: x}
places: {p: {kind: site}, q: {kind: site, unverified: "nobody looked"}}
networks: {control: {cidr: 10.20.0.0/24, vlan: 20, about: {cidr: {from: document, ref: plan.pdf}, vlan: {from: agent, assumed: "a usual one"}}}}
devices:
  node1: {kind: server, in: p, about: {".": {from: talk, ref: r-1, by: Ana}}}
  sw1: {kind: switch, in: p}
guests: {g1: {unverified: "from an old list"}}
units: {well: {role: control, in: p, redundancy: none, may-stop-for: 10m, about: {may-stop-for: {from: talk, ref: r-1, by: Ana, others: [{value: 5m, from: document, ref: a.pdf}]}}}}
links:
- {a: node1:1, b: sw1:1, kind: uplink, vlan: 20}
- {a: node1:2, b: sw1:2, kind: uplink, unverified: "not traced"}
tweaks:
- {id: stop, label: L, group: G, set: units.well.may-stop-for, value: duration, min: 5m, max: 1h, affects: A, by: person}
- {id: vlan, label: L, group: G, set: networks.control.vlan, value: number, min: 2, max: 100, affects: A, by: agent}
`

func TestClaims(t *testing.T) {
	for name, c := range map[string]struct {
		edits []string // old, new, old, new ...
		want  []string
	}{
		"nothing":                {nil, nil},
		"other order and quotes": {[]string{"{kind: switch, in: p}", "{in: \"p\", 'kind': switch}"}, nil},
		// said
		"a new word of a person's":   {[]string{"sw1: {kind: switch, in: p}", "sw1: {kind: switch, in: p, about: {in: {from: talk, by: Bo}}}"}, []string{"said devices.sw1.about.in Bo"}},
		"a talk with nobody named":   {[]string{"sw1: {kind: switch, in: p}", "sw1: {kind: switch, in: p, about: {in: {from: talk}}}"}, []string{"said devices.sw1.about.in"}},
		"a document that Bo brought": {[]string{"ref: plan.pdf}", "ref: plan.pdf, by: Bo}"}, []string{"said networks.control.about.cidr Bo"}},
		"another person":             {[]string{`".": {from: talk, ref: r-1, by: Ana}`, `".": {from: talk, ref: r-1, by: Bo}`}, []string{"said devices.node1.about.. Bo"}},
		"another talk":               {[]string{`".": {from: talk, ref: r-1`, `".": {from: talk, ref: r-2`}, []string{"said devices.node1.about.. Ana"}},
		"a new device with a word":   {[]string{"  sw1: {kind", "  new: {kind: server, in: p, about: {in: {from: talk, by: Bo}}}\n  sw1: {kind"}, []string{"said devices.new.about.in Bo"}},
		"a source that is a talk":    {[]string{"ref: a.pdf}]", "ref: a.pdf}, {value: 7m, from: talk}]"}, []string{"said units.well.about.may-stop-for.others[1]"}},
		// said of a value that is another one
		"a value and a person for it":          {[]string{"sw1: {kind: switch, in: p}", "sw1: {kind: switch, in: q, about: {in: {from: talk, by: Bo}}}"}, []string{"said-other devices.sw1.about.in Bo"}},
		"and nobody named":                     {[]string{"10.20.0.0/24", "10.21.0.0/24", "{from: document, ref: plan.pdf}", "{from: talk}"}, []string{"said-other networks.control.about.cidr"}},
		"a person for the other value":         {[]string{"sw1: {kind: switch, in: p}", "sw1: {kind: switch, in: q, about: {in: {from: document, ref: a}, kind: {from: talk, by: Bo}}}"}, []string{"said devices.sw1.about.kind Bo"}},
		"a person for the whole item":          {[]string{"sw1: {kind: switch, in: p}", "sw1: {kind: switch, in: q, about: {\".\": {from: talk, by: Bo}}}"}, []string{"said-other devices.sw1.about.. Bo"}},
		"and another source for that value":    {[]string{"sw1: {kind: switch, in: p}", "sw1: {kind: switch, in: q, about: {\".\": {from: talk, by: Bo}, in: {from: document, ref: a}}}"}, []string{"said devices.sw1.about.. Bo"}},
		"a value that is gone, by a person":    {[]string{"kind: uplink, vlan: 20}", "kind: uplink, about: {\".\": {from: talk, by: Bo}}}"}, []string{"said-other links[0].about.. Bo"}},
		"a value that is new, by a person":     {[]string{"sw1: {kind: switch, in: p}", "sw1: {kind: switch, in: p, label: x, about: {label: {from: talk, by: Bo}}}"}, []string{"said devices.sw1.about.label Bo"}},
		"a part of a value":                    {[]string{"sw1: {kind: switch, in: p}", "sw1: {kind: switch, in: p, addr: {a: 1}}"}, nil},
		"a new device beside one that moved":   {[]string{"  sw1: {kind: switch, in: p}", "  new: {kind: server, in: p, about: {in: {from: talk, by: Bo}}}\n  sw1: {kind: switch, in: q, about: {in: {from: document, ref: a}}}"}, []string{"said devices.new.about.in Bo"}},
		"another source that a person brought": {[]string{"10.20.0.0/24", "10.21.0.0/24", "ref: plan.pdf}", "ref: new.pdf, by: Bo}"}, []string{"said-other networks.control.about.cidr Bo"}},
		// settled
		"assumed is gone":             {[]string{`{from: agent, assumed: "a usual one"}`, "{from: standard, ref: 'joy: x'}"}, []string{"settled networks.control.about.vlan assumed"}},
		"assumed is blank":            {[]string{`assumed: "a usual one"`, `assumed: " "`}, []string{"settled networks.control.about.vlan assumed"}},
		"assumed in other words":      {[]string{"a usual one", "the usual one"}, nil},
		"the whole about is gone":     {[]string{`, vlan: {from: agent, assumed: "a usual one"}`, ""}, []string{"settled networks.control.about.vlan assumed"}},
		"unverified is gone":          {[]string{`, unverified: "nobody looked"`, ""}, []string{"settled places.q unverified"}},
		"and of what has no about":    {[]string{`{unverified: "from an old list"}`, "{}"}, []string{"settled guests.g1 unverified"}},
		"with its item":               {[]string{`, q: {kind: site, unverified: "nobody looked"}`, ""}, []string{"settled places.q unverified"}},
		"a source that disagreed":     {[]string{", others: [{value: 5m, from: document, ref: a.pdf}]", ""}, []string{"settled units.well.about.may-stop-for others"}},
		"a source that says another":  {[]string{"{value: 5m, from", "{value: 10m, from"}, []string{"settled units.well.about.may-stop-for others"}},
		"of a link, with one before":  {[]string{"links:\n", "links:\n- {a: node1:0, b: sw1:0, kind: uplink}\n", `, unverified: "not traced"`, ""}, []string{"settled links[2] unverified"}},
		"a link before, and no claim": {[]string{"links:\n", "links:\n- {a: node1:0, b: sw1:0, kind: uplink}\n"}, nil},
		// moved
		"a value with its own about":         {[]string{"10.20.0.0/24", "10.21.0.0/24"}, []string{"moved networks.control.cidr"}},
		"a value and its about":              {[]string{"10.20.0.0/24", "10.21.0.0/24", "ref: plan.pdf", "ref: new.pdf"}, nil},
		"a value of an item with an about":   {[]string{"node1: {kind: server, in: p", "node1: {kind: server, in: q"}, []string{"moved devices.node1.in"}},
		"a value that nothing is said of":    {[]string{"sw1: {kind: switch, in: p}", "sw1: {kind: switch, in: q}"}, []string{"moved devices.sw1.in"}},
		"a value that something is now said": {[]string{"sw1: {kind: switch, in: p}", "sw1: {kind: switch, in: q, about: {in: {from: document, ref: a}}}"}, nil},
		"another is said of another value":   {[]string{"sw1: {kind: switch, in: p}", "sw1: {kind: switch, in: q, about: {kind: {from: document, ref: a}}}"}, []string{"moved devices.sw1.in"}},
		"a value that is gone":               {[]string{"kind: uplink, vlan: 20", "kind: uplink"}, []string{"moved links[0].vlan gone"}},
		"a number that is a text now":        {[]string{"vlan: 20, about", `vlan: "20", about`}, []string{"moved networks.control.vlan"}},
		"a value of a link, with one before": {[]string{"links:\n", "links:\n- {a: node1:0, b: sw1:0, kind: uplink}\n", "kind: uplink, vlan: 20", "kind: uplink, vlan: 30"}, []string{"moved links[1].vlan"}},
		// A source that is gone or says less is no new source.
		"without its about":              {[]string{"10.20.0.0/24", "10.21.0.0/24", "cidr: {from: document, ref: plan.pdf}, ", ""}, []string{"moved networks.control.cidr"}},
		"and that of a talk":             {[]string{"stop-for: 10m, about: {may-stop-for: {from: talk, ref: r-1, by: Ana, others: [{value: 5m, from: document, ref: a.pdf}]}}", "stop-for: 20m"}, []string{"settled units.well.about.may-stop-for others", "moved units.well.may-stop-for"}},
		"without that of the item":       {[]string{"in: p, about: {\".\": {from: talk, ref: r-1, by: Ana}}", "in: q"}, []string{"moved devices.node1.in"}},
		"gone with its about":            {[]string{"cidr: 10.20.0.0/24, ", "", "cidr: {from: document, ref: plan.pdf}, ", ""}, []string{"moved networks.control.cidr gone"}},
		"its about has less":             {[]string{"10.20.0.0/24", "10.21.0.0/24", ", ref: plan.pdf", ""}, []string{"moved networks.control.cidr"}},
		"its about is the item's":        {[]string{"10.20.0.0/24", "10.21.0.0/24", "about: {cidr: {from: document, ref: plan.pdf}", "about: {\".\": {from: document, ref: new.pdf}"}, []string{"moved networks.control.cidr"}},
		"its about is another value's":   {[]string{"10.20.0.0/24", "10.21.0.0/24, label: x", "about: {cidr:", "about: {label:"}, []string{"moved networks.control.cidr"}},
		"the item's about has less":      {[]string{"in: p, about: {\".\": {from: talk, ref: r-1, by: Ana}}", "in: q, about: {\".\": {from: talk, ref: r-1}}"}, []string{"moved devices.node1.in", "said-other devices.node1.about.."}},
		"a copy of the item's source":    {[]string{"in: p, about: {\".\": {from: talk, ref: r-1, by: Ana}}", "in: q, about: {\".\": {from: talk, ref: r-1, by: Ana}, in: {from: talk, ref: r-1, by: Ana}}"}, []string{"moved devices.node1.in", "said-other devices.node1.about.in Ana"}},
		"only another source that isn't": {[]string{"stop-for: 10m, about", "stop-for: 20m, about", "ref: a.pdf}]", "ref: a.pdf}, {value: 7m, from: document, ref: b.pdf}]"}, []string{"moved units.well.may-stop-for"}},
		"the item has a new source":      {[]string{"in: p, about: {\".\": {from: talk, ref: r-1, by: Ana}}", "in: q, about: {\".\": {from: document, ref: a.pdf}}"}, nil},
		"status for unverified":          {[]string{`unverified: "nobody looked"`, "status: existing"}, []string{"settled places.q unverified"}},
		// The same item under another name.
		"an id in other case":            {[]string{"sw1: {kind: switch, in: p}", "SW1: {kind: switch, in: q}"}, []string{"moved devices.SW1.in"}},
		"a link that gets an id":         {[]string{"{a: node1:1, b: sw1:1, kind: uplink, vlan: 20}", "{id: l1, a: node1:1, b: sw1:1, kind: uplink, vlan: 30}"}, []string{"moved links[0].vlan"}},
		"a link the other way round":     {[]string{"{a: node1:2, b: sw1:2, kind: uplink, unverified: \"not traced\"}", "{a: sw1:2, b: node1:2, kind: uplink}"}, []string{"settled links[1] unverified", "moved links[1].a", "moved links[1].b"}},
		"an item with another id":        {[]string{"sw1: {kind: switch, in: p}", "sw9: {kind: switch, in: q}"}, nil},             // can't be told from another item
		"a link that ends at another":    {[]string{"b: sw1:1, kind: uplink, vlan: 20", "b: sw1:9, kind: uplink, vlan: 30"}, nil}, // nor this
		"two links that change places":   {[]string{"- {a: node1:1, b: sw1:1, kind: uplink, vlan: 20}\n", "", "unverified: \"not traced\"}\n", "unverified: \"not traced\"}\n- {a: node1:1, b: sw1:1, kind: uplink, vlan: 20}\n"}, nil},
		"a tweak under another id":       {[]string{"id: vlan, ", "id: vl, ", "max: 100", "max: 200"}, []string{"tweak tweaks.vl max"}},
		"and no wider":                   {[]string{"id: vlan, ", "id: vl, "}, nil},
		"one that takes another's value": {[]string{"tweaks:\n", "tweaks:\n- {id: new, set: networks.control.vlan, min: 1, max: 100, by: agent}\n"}, []string{"tweak tweaks.new min"}},
		// tweak
		"a new tweak of a person's": {[]string{"tweaks:\n", "tweaks:\n- {id: new, set: a, by: person}\n"}, []string{"tweak tweaks.new by: person"}},
		"a new one of the agent's":  {[]string{"tweaks:\n", "tweaks:\n- {id: new, set: a, by: agent}\n"}, nil},
		"the agent's is a person's": {[]string{"by: agent", "by: person"}, []string{"tweak tweaks.vlan by: person"}},
		"a person's sets another":   {[]string{"set: units.well.may-stop-for", "set: units.tank.may-stop-for"}, []string{"tweak tweaks.stop set"}},
		"a lower min":               {[]string{"min: 5m", "min: 60s"}, []string{"tweak tweaks.stop min"}},
		"a higher min":              {[]string{"min: 5m", "min: 1h"}, nil},
		"a higher max":              {[]string{"max: 100", "max: 1e3"}, []string{"tweak tweaks.vlan max"}},
		"a lower max":               {[]string{"max: 100", "max: 99"}, nil},
		"no max":                    {[]string{", max: 100", ""}, []string{"tweak tweaks.vlan max"}},
		"a max that is no number":   {[]string{"max: 100", "max: .nan"}, []string{"tweak tweaks.vlan max"}},
	} {
		is := claimsBase
		for i := 0; i < len(c.edits); i += 2 {
			if !strings.Contains(is, c.edits[i]) {
				t.Fatalf("%s: no %q", name, c.edits[i])
			}
			is = strings.Replace(is, c.edits[i], c.edits[i+1], 1)
		}
		got, all, err := Claims([]byte(claimsBase), []byte(is), 20)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		var said []string
		for _, x := range got {
			said = append(said, strings.Join(strings.Fields(fmt.Sprint(x.Claim, " ", x.At, " ", x.What, " ", x.By)), " "))
		}
		n := 0
		for _, k := range all {
			n += k
		}
		if !slices.Equal(said, c.want) || n != len(c.want) {
			t.Errorf("%s:\n got %q (%d)\nwant %q", name, said, n, c.want)
		}
	}
}

// A value deep in an item, in a list or added to a value: what speaks of it is found by the path that `about` has.
func TestWhatIsSaidOfAValueWithin(t *testing.T) {
	const was = "devices: {d: {in: p, addr: {x: 1, l: [{mac: a}, {mac: b}]}, ports: [1, 2]}}\n"
	for name, c := range map[string]struct{ is, want string }{
		"a part":                {"addr: {x: 2, l: [{mac: a}, {mac: b}]}, ports: [1, 2], about: {addr.x: {by: Bo}}", "said-other addr.x"},
		"in a list":             {"addr: {x: 1, l: [{mac: a}, {mac: c}]}, ports: [1, 2], about: {'addr.l[1].mac': {by: Bo}}", "said-other addr.l[1].mac"},
		"the other in the list": {"addr: {x: 1, l: [{mac: a}, {mac: c}]}, ports: [1, 2], about: {'addr.l[1].mac': {ref: a}, 'addr.l[0].mac': {by: Bo}}", "said addr.l[0].mac"},
		"a list of values":      {"addr: {x: 1, l: [{mac: a}, {mac: b}]}, ports: [1, 3], about: {ports: {by: Bo}}", "said-other ports"},
		"a longer list":         {"addr: {x: 1, l: [{mac: a}, {mac: b}]}, ports: [1, 2, 3], about: {ports: {by: Bo}}", "said-other ports"},
		"added to a value":      {"addr: {x: 1, y: 2, l: [{mac: a}, {mac: b}]}, ports: [1, 2], about: {addr: {by: Bo}}", "said-other addr"},
		"and with its own":      {"addr: {x: 1, y: 2, l: [{mac: a}, {mac: b}]}, ports: [1, 2], about: {addr: {by: Bo}, addr.y: {ref: a}}", "said addr"},
		"none of it":            {"addr: {x: 1, l: [{mac: a}, {mac: b}]}, ports: [1, 2], about: {addr: {by: Bo}}", "said addr"},
	} {
		got, _, err := Claims([]byte(was), []byte("devices: {d: {in: p, "+c.is+"}}\n"), 20)
		if kind, at, _ := strings.Cut(c.want, " "); err != nil || len(got) != 1 || string(got[0].Claim) != kind || got[0].At != "devices.d.about."+at || got[0].By != "Bo" {
			t.Errorf("%s: %+v %v", name, got, err)
		}
	}
}

// Of a new file each word of a person's is new. With the file gone its doubts are too. What is no YAML can't be compared.
func TestClaimsOfAFileThatCameOrWent(t *testing.T) {
	_, all, err := Claims(nil, []byte(claimsBase), 1)
	if err != nil || all[ClaimSaid] != 2 || all[ClaimTweak] != 1 || all[ClaimSettled]+all[ClaimMoved] != 0 {
		t.Errorf("new: %v %v", all, err)
	}
	got, all, err := Claims([]byte(claimsBase), nil, 1)
	if err != nil || all[ClaimSettled] != 5 || all[ClaimSaid]+all[ClaimMoved]+all[ClaimTweak] != 0 || len(got) != 1 {
		t.Errorf("gone: %v %v %v", all, got, err)
	}
	for _, bad := range []string{"a: [", "a: 1\na: 2\n"} {
		if _, _, err := Claims([]byte(claimsBase), []byte(bad), 1); err == nil {
			t.Errorf("%q was compared", bad)
		}
		if _, _, err := Claims([]byte(bad), []byte(claimsBase), 1); err == nil {
			t.Errorf("%q was compared", bad)
		}
	}
	for _, odd := range []string{"", "x", "- a\n", "devices: 3\nlinks: {a: 1}\nflows: [1, [2]]\ntweaks: {a: 1}\nunits: [a]\n", "devices: {a: {about: [1]}, '': {'': 1}}\ntweaks: [1, {}]\n"} {
		for _, other := range []string{claimsBase, "devices: {a: 1, '': {'': 2}}\nflows: [2, 1]\n"} {
			if _, _, err := Claims([]byte(odd), []byte(other), 1); err != nil {
				t.Errorf("%q: %v", odd, err)
			}
			if _, _, err := Claims([]byte(other), []byte(odd), 1); err != nil {
				t.Errorf("%q: %v", odd, err)
			}
		}
	}
}

// A file that is made to be much work, with long keys that aliases repeat, is compared in seconds.
func TestClaimsAreBounded(t *testing.T) {
	var b strings.Builder
	key := strings.Repeat("k", 1000)
	b.WriteString("x: &a {" + key + ": &v 1, z: 2}\ndevices:\n")
	for i := range 9000 {
		fmt.Fprintf(&b, "  d%d: {a: *a, b: [*a, *a, *a], about: {a.z: {from: talk, by: B}}}\n", i)
	}
	old := b.String()
	from := time.Now()
	got, all, err := Claims([]byte(old), []byte(strings.Replace(strings.Replace(old, "z: 2", "z: 3", 1), "&v 1", "&v 4", 1)), 20)
	if err != nil {
		t.Fatal(err)
	}
	if all[ClaimMoved] < 9000 || len(got) != 20 || time.Since(from) > 20*time.Second {
		t.Errorf("%v, %d shown, %s", all, len(got), time.Since(from))
	}
	for _, x := range got {
		if len(x.At) > maxClaimPath+10 {
			t.Errorf("a path of %d bytes", len(x.At))
		}
	}
}
