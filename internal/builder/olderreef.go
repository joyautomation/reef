package builder

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/joyautomation/reef/internal/store"
	"github.com/joyautomation/reef/internal/system"
)

// maxOlderNames is how many bytes of names each list in olderReef gets. The first name is there in any case.
const maxOlderNames = 70

// olderReef is the flag for a change of the site design that another instance may restart all its units for, as its
// Reef is from before the rule that it restarts none. The plan and the rollout name no unit then, and
// nothing goes there one after the other. nil for none. An instance that the change itself adds runs nothing yet.
//
// A revert gets it too. So whatever can't be read here is no error, but for ctx's end.
func (b *Builder) olderReef(ctx context.Context, base, commit string, changed []string) (*store.Flag, error) {
	if b.System == nil || !slices.ContainsFunc(changed, func(p string) bool { return SiteFile(p) || p == "approvers.yaml" }) {
		return nil, nil
	}
	prev, err := b.System(base)
	if err != nil {
		prev = nil
	}
	next, err := b.System(commit)
	if err != nil {
		next = prev // the checks say what is wrong with it
	}
	if Ending(ctx) {
		return nil, ctx.Err()
	}
	if next == nil {
		return nil, nil
	}
	var others []string
	for _, i := range next.Instances {
		if i.Name != b.Instance && (prev == nil || slices.Contains(prev.Instances, system.Instance{Name: i.Name})) {
			others = append(others, i.Name)
		}
	}
	old, silent := []string(nil), others
	if b.NoDesign != nil {
		old, silent = b.NoDesign(others)
	}
	var say []string
	if len(old) > 0 {
		runs := "runs an older Reef and restarts all its units"
		if len(old) > 1 {
			runs = "run an older Reef and restart all their units"
		}
		say = append(say, fmt.Sprintf("%s %s for this change, all at once. Update Reef there first.", someNames(old), runs))
	}
	if len(silent) > 0 {
		say = append(say, fmt.Sprintf("Reef doesn't know which version runs on %s, as no report says it. An older one restarts all its units for this change, all at once. "+
			"Update Reef there first.", someNames(silent)))
	}
	if len(say) == 0 {
		return nil, nil
	}
	return &store.Flag{Kind: store.FlagOlderReef, Severity: store.Red, Detail: strings.Join(say, " ")}, nil
}

// someNames is as much of the list as maxOlderNames has room for, and how many more there are.
func someNames(names []string) string {
	n, size := 1, len(names[0])
	for n < len(names) && size+2+len(names[n]) <= maxOlderNames {
		size += 2 + len(names[n])
		n++
	}
	some := strings.Join(names[:n], ", ")
	if n < len(names) {
		some += fmt.Sprintf(" and %d more", len(names)-n)
	}
	return some
}

// olderOf is the sentence of olderReef among flags, "" for none.
func olderOf(flags []store.Flag) string {
	if i := slices.IndexFunc(flags, func(f store.Flag) bool { return f.Kind == store.FlagOlderReef }); i >= 0 {
		return flags[i].Detail
	}
	return ""
}
