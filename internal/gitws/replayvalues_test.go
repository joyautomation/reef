package gitws

import (
	"strings"
	"testing"
)

// Main changes a limit of the tag whose start value a person set: git leaves it to the agent, or the result has both,
// and then the builder reads the values again in it (TestValuesInWhatLands).
func TestMainChangesTheSameTag(t *testing.T) {
	tag := func(init, max string, between int) string {
		return "name: a\ntags:\n- name: SP\n  role: setpoint\n  init: " + init + "\n" + strings.Repeat("  # a line\n", between) + "  max: " + max + "\n- name: B\n  role: state\n"
	}
	for between, conflict := range map[int]bool{0: true, 1: false, 5: false} {
		r, main := newRepo(t, map[string]string{"units/a/nautilus.yaml": tag("50", "100", between)})
		mine, err := r.Replace(ctx, id1, main, map[string][]byte{"units/a/nautilus.yaml": []byte(tag("62", "100", between))})
		if err != nil {
			t.Fatal(err)
		}
		head := seed(t, r, main, map[string]string{"units/a/nautilus.yaml": tag("50", "60", between)}, nil)
		rp, err := r.Rebase(ctx, id1, mine.Commit, head)
		if err != nil || (rp.Conflict != "") != conflict {
			t.Errorf("%d lines between: %+v, %v", between, rp, err)
			continue
		}
		if !conflict && treeFiles(t, r, rp.Commit)["units/a/nautilus.yaml"] != tag("62", "60", between) {
			t.Errorf("%d lines between: %s", between, treeFiles(t, r, rp.Commit)["units/a/nautilus.yaml"])
		}
	}
}
