package reconcile

import (
	"context"
	"testing"
	"time"

	"github.com/joyautomation/reef/internal/contract"
)

// The files of the site design restart nothing, by exactly these names.
func TestTheDesignRestartsNothing(t *testing.T) {
	for _, c := range []struct {
		root    []string
		restart bool
	}{
		{[]string{"site.yaml"}, false},
		{[]string{"tests.yaml"}, false},
		{[]string{"approvers.yaml"}, false},
		{[]string{"site/sw1.conf.tmpl", "site/deep/er/README", "site/units/a/x.st"}, false},
		{[]string{"site.yaml", "site/sw1.conf.tmpl", "tests.yaml", "approvers.yaml", "system.yaml"}, false},
		{[]string{"site.yaml", "shared/limits.yaml"}, true},
		{[]string{"Site.yaml"}, true},
		{[]string{"TESTS.yaml"}, true},
		{[]string{"approvers.yml"}, true},
		{[]string{"site.yml"}, true},
		{[]string{"site.yaml "}, true},
		{[]string{"site.yaml.orig"}, true},
		{[]string{"site"}, true}, // a file, or a link whatever it leads to
		{[]string{"site/"}, true},
		{[]string{"SITE/x"}, true},
		{[]string{"sites/x"}, true},
		{[]string{"site/../shared/x"}, true},
		{[]string{"site//x"}, true},
		{[]string{"./site.yaml"}, true},
		{[]string{"/site/x"}, true},
		{[]string{"site.yaml/x"}, true},
		{[]string{"tests.yaml/x"}, true},
		{[]string{"approvers.yaml/x"}, true},
		{[]string{"shared/site.yaml"}, true},
		{[]string{"x/site/y"}, true},
	} {
		h := newHost("a")
		h.run["a"] = "c0"
		r := &Reconciler{Host: h, Instance: "dev-1", HealthWait: 10 * time.Millisecond}
		res, err := r.Apply(context.Background(), contract.ApplyRequest{Commit: "c1", Prev: "c0", Changed: map[string][]string{"": c.root}})
		if err != nil {
			t.Fatal(err)
		}
		ua := action(res, "a")
		if c.restart && ua.Action != contract.ActionRestart || !c.restart && (ua.Action != contract.ActionNone || h.run["a"] != "c1") {
			t.Errorf("root %v: %+v run=%q calls=%v", c.root, ua, h.run["a"], h.calls)
		}
	}
}

// A change of the site design together with a unit's files restarts that unit and no other. The same names in a unit's
// own folder are files of the unit.
func TestADesignAndAUnitRestartThatUnitOnly(t *testing.T) {
	for _, own := range []string{"tags/x.yaml", "site.yaml", "site/x", "tests.yaml", "approvers.yaml"} {
		h := newHost("a", "b")
		h.run["a"], h.run["b"] = "c0", "c0"
		r := &Reconciler{Host: h, Instance: "dev-1", HealthWait: 10 * time.Millisecond}
		res, err := r.Apply(context.Background(), contract.ApplyRequest{Commit: "c1", Prev: "c0",
			Changed: map[string][]string{"": {"site.yaml", "site/x"}, "a": {own}}})
		if err != nil {
			t.Fatal(err)
		}
		if a, b := action(res, "a"), action(res, "b"); a.Action != contract.ActionRestart || b.Action != contract.ActionNone || h.run["b"] != "c1" {
			t.Errorf("%s: a %+v, b %+v, calls %v", own, a, b, h.calls)
		}
	}
}
