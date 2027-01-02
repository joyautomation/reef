package builder

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/joyautomation/reef/internal/store"
)

// The gate gets what was before when a change can break the design without touching it, and the folder goes again.
func TestTheGateGetsWhatWasBeforeForTheDesign(t *testing.T) {
	for name, c := range map[string]struct {
		site   string
		script string
		want   bool
	}{
		"system.yaml":            {claimsSite, "echo '# x' >> system.yaml\n", true},
		"a new unit":             {claimsSite, "mkdir -p units/new && echo 'name: new' > units/new/nautilus.yaml\n", true},
		"plant.yaml":             {claimsSite, "echo 'a: 1' > units/lift/plant.yaml\n", true},
		"the design itself":      {claimsSite, "echo '# x' >> site.yaml; echo '# x' >> system.yaml\n", false},
		"a unit's program":       {claimsSite, "echo '(* x *)' >> units/lift/programs/main.st\n", false},
		"system.yaml, no design": {"", "echo '# x' >> system.yaml\n", false},
	} {
		t.Run(name, func(t *testing.T) {
			e, _ := svcSetup(t, "mkdir -p units/lift/programs\n"+c.script+"echo '@cost 0.10'\n")
			if c.site != "" {
				e.ws.commitOnMain(map[string]string{"site.yaml": c.site})
			}
			var got GateSpec
			had := false
			e.gate.says = func(s GateSpec) []store.GateStep {
				if !s.Look {
					got = s
					_, err := os.Stat(filepath.Join(s.SiteBase, "site.yaml"))
					had = s.SiteBase != "" && err == nil
				}
				return nil
			}
			id := e.create("x", "")
			e.step()
			e.want(id, store.Review)
			if had != c.want || (got.SiteBase != "") != c.want {
				t.Errorf("%q, its site.yaml there: %v; changed %v", got.SiteBase, had, got.Changed)
			}
			if got.SiteBase != "" {
				if _, err := os.Stat(got.SiteBase); err == nil {
					t.Error("the folder is still there")
				}
			}
		})
	}
}
