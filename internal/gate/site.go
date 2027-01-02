package gate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"slices"
	"strings"

	"github.com/joyautomation/reef/internal/builder"
	"github.com/joyautomation/reef/internal/gap"
	"github.com/joyautomation/reef/internal/manifest"
	"github.com/joyautomation/reef/internal/plainfs"
	"github.com/joyautomation/reef/internal/sandbox"
	"github.com/joyautomation/reef/internal/store"
)

// The site check loads the design of the change's tree as `reef gap` does. An agent shaped that design, and a small
// one can ask for a lot of memory and time (templates), so it is loaded in the gate's sandbox, under its
// limits: by this same program, which the sandbox runs anyway, started again with siteArg.
const (
	siteArg   = "reef-site-check"
	selfExe   = "/proc/self/exe"
	maxDesign = 50 // the problems that a card lists
)

// The IDs of what the site check finds.
const (
	siteBroken = "site/design"   // the design doesn't load
	siteNotRun = "site/not-read" // the check came to no answer
)

// init is the program inside the sandbox: it looks at the folder and prints what it finds.
func init() {
	if len(os.Args) == 3 && os.Args[1] == siteArg {
		if err := lookAtSite(os.Args[2]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
}

// siteFound is what the program prints.
type siteFound struct {
	All      int           `json:"all"`
	Problems []gap.Problem `json:"problems"`
}

func lookAtSite(dir string) error {
	fsys, err := plainfs.Open(dir)
	if err != nil {
		return err
	}
	defer fsys.Close()
	var f siteFound
	f.Problems, f.All = gap.CheckDesign(fsys, maxDesign)
	for i := range f.Problems {
		f.Problems[i].Text = clip(f.Problems[i].Text, maxMessage)
		f.Problems[i].File = clip(f.Problems[i].File, 500)
	}
	return json.NewEncoder(os.Stdout).Encode(f)
}

// siteOf loads the design in dir, an export. No finding means that it loads. An error is the gate's own, or ctx's.
func (g *Gate) siteOf(ctx context.Context, dir string) ([]store.Diagnostic, error) {
	not := func(why string) []store.Diagnostic {
		return []store.Diagnostic{{ID: siteNotRun, File: "site.yaml", Message: "the design (site.yaml, tests.yaml, site/) couldn't be checked: " + why}}
	}
	o, bad, err := g.finish(ctx, g.Runner, sandbox.Spec{
		Profile:  sandbox.Gate,
		Argv:     []string{selfExe, siteArg, "/work"},
		Dir:      "/work",
		ReadOnly: []sandbox.Bind{{Src: dir, Dst: "/work"}},
	}, "", store.StepReefCheck, []string{"(no: the site check)"})
	switch {
	case ctx.Err() != nil:
		return nil, ctx.Err()
	case errors.Is(err, sandbox.ErrOOM):
		return not("it takes more memory than the check has"), nil
	case err != nil:
		return nil, err
	case bad != nil && bad.Diagnostics[0].ID == timeoutID:
		return not("it takes longer than " + g.timeout().String()), nil
	case bad != nil:
		return not("there is too much to say about it"), nil
	}
	var f siteFound
	if o.code != 0 || json.Unmarshal([]byte(o.out), &f) != nil {
		return not(fmt.Sprintf("the check ended with %d%s", o.code, clip(o.detail, 500))), nil
	}
	var out []store.Diagnostic
	for _, p := range f.Problems {
		out = append(out, store.Diagnostic{ID: siteBroken, File: clip(p.File, 500), Line: p.Line, Message: clip(p.Text, maxMessage)})
	}
	if f.All > len(out) {
		out = append(out, store.Diagnostic{ID: siteBroken, File: "site.yaml", Message: fmt.Sprintf("and %d more problems with the design", f.All-len(out))})
	}
	return out, nil
}

// siteStep is what the site check says of the change: nothing when it isn't asked, or has nothing to say. Errors fail
// the change, and warnings are for the card alone.
func (g *Gate) siteStep(ctx context.Context, spec builder.GateSpec) ([]store.Diagnostic, error) {
	if spec.Look || !builder.TouchesSite(spec.Changed, spec.Added, spec.Removed) || !hasSite(spec.Dir) {
		return nil, nil
	}
	found, err := g.siteOf(ctx, spec.Dir)
	if err != nil && (!spec.Revert || ctx.Err() != nil) {
		return nil, fmt.Errorf("gate: the site check: %w", err)
	}
	if err != nil {
		found = []store.Diagnostic{{ID: siteNotRun, File: "site.yaml", Message: "the design couldn't be checked: " + clip(err.Error(), 300)}}
	}
	if len(found) == 0 {
		return nil, nil
	}
	why := ""
	switch {
	case spec.Revert:
		why = "The design of the site doesn't load after this. That stops no revert. Put it right in a change of its own"
	case slices.ContainsFunc(spec.Changed, builder.SiteFile):
	case onlyTakesAway(spec):
		why = "The design of the site doesn't load after this. The change takes units or instances off and adds none, so that doesn't stop it. Change the design too"
	case spec.SiteBase != "" && hasSite(spec.SiteBase):
		was, err := g.siteOf(ctx, spec.SiteBase)
		if err != nil {
			return nil, fmt.Errorf("gate: the site check of what was before: %w", err)
		}
		if len(was) > 0 {
			why = "The design of the site didn't load before this change either, and this change doesn't touch it. So that doesn't stop it"
		}
	}
	sev := store.SevError
	if why != "" {
		sev = store.SevWarning
		found = append([]store.Diagnostic{{ID: siteBroken, File: "site.yaml", Message: why}}, found...)
	}
	for i := range found {
		found[i].Severity = sev
	}
	return found, nil
}

func hasSite(dir string) bool {
	_, err := os.Lstat(path.Join(dir, "site.yaml"))
	return err == nil
}

// onlyTakesAway says whether system.yaml has nothing after the change that it didn't have before, by the names of its
// instances and of the units that they run, and less of something: a stop of a unit, or an undo.
func onlyTakesAway(spec builder.GateSpec) bool {
	if spec.SiteBase == "" {
		return false
	}
	read := func(dir string) (s *manifest.System, ok bool) {
		fsys, err := plainfs.Open(dir)
		if err != nil {
			return nil, false
		}
		defer fsys.Close()
		s, err = manifest.ReadSystem(fsys, manifest.FormatReef)
		return s, err == nil
	}
	was, ok1 := read(spec.SiteBase)
	is, ok2 := read(spec.Dir)
	if !ok1 || !ok2 {
		return false
	}
	within := func(a, b []string) bool {
		in := map[string]bool{}
		for _, x := range b {
			in[x] = true
		}
		return !slices.ContainsFunc(a, func(x string) bool { return !in[x] })
	}
	same := within(was.Units, is.Units) && within(was.Instances, is.Instances)
	return within(is.Units, was.Units) && within(is.Instances, was.Instances) && !same
}

// covered says whether the site check answers for the file p: one of the design, in a tree that has a site.yaml. A
// revert can take the whole design out, which leaves nothing to check.
func covered(spec builder.GateSpec, site bool, p string) bool {
	return builder.SiteFile(p) && path.Clean(p) == p && !strings.HasSuffix(p, "/") && (site || spec.Revert)
}
