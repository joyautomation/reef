package builder

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"

	"github.com/joyautomation/reef/internal/api"
	"github.com/joyautomation/reef/internal/authz"
	"github.com/joyautomation/reef/internal/store"
)

// The round that puts the values that a person set into the change. It is Reef's own: no agent, no lease and no cost,
// and then the whole gate. A round that is cut, or that can't be made, leaves the change as it was: a request
// that failed for it would take the person's values with it.

const (
	whyValuesFailed = "Reef couldn't put the values that a person set into the change, and its log says why. This is the change without them. Take them back, or try again"
	whyValuesCut    = "Reef ended several times while it put the values that a person set into the change. This is the change without them. Take them back, or try again"
	whyValuesCheck  = "Reef couldn't run the checks with the values that a person set in the change, and its log says why. This is the change without them. Take them back, or try again"
	whyNoValues     = "no value was left to put into the change, so it is as it was"
)

// valuesRound: r's latest round puts values in, and its commit isn't saved yet.
func valuesRound(r store.Request) bool {
	l := r.Latest()
	return l != nil && l.Kind == store.RoundValues && l.Agent == ReefAgent && l.Commit == ""
}

// ValuesRound implements api.Service.
func (s *Service) ValuesRound(ctx context.Context, c api.Caller, id string, b api.ValuesRoundBody) (api.Detail, error) {
	if err := only(c, authz.Front); err != nil {
		return api.Detail{}, err
	}
	if err := person(c); err != nil {
		return api.Detail{}, err
	}
	r, err := s.get(id)
	if err != nil {
		return api.Detail{}, err
	}
	seen := api.ValuesBody{Commit: b.Commit, Version: b.Version}
	takes := func(r *store.Request) error {
		if r.State != store.Review {
			return &store.WrongStateError{State: r.Shown(), Why: "values go into a change that is in review"}
		}
		return takesValues(c, r, seen)
	}
	if err := takes(&r); err != nil {
		return api.Detail{}, err
	}
	in, err := s.Builder.valuesIn(ctx, r)
	if err != nil {
		return api.Detail{}, err
	}
	if len(in.open) == 0 {
		return api.Detail{}, &store.WrongStateError{State: r.Shown(), Why: "the change has every value that a person set and that fits it"}
	}
	return s.act(ctx, c, []authz.Kind{authz.Front}, id, store.Queued, store.From(store.Review, func(x *store.Request) error {
		if err := takes(x); err != nil {
			return err
		}
		x.NextRound = store.RoundValues
		return nil
	}))
}

// startValues begins that round.
func (b *Builder) startValues(ctx context.Context, r store.Request) error {
	r, err := b.Store.Transition(r.ID, store.Working, store.From(store.Queued, func(x *store.Request) error {
		if x.NextRound != store.RoundValues {
			return &store.WrongStateError{State: x.Shown(), Why: "its next round is another one"}
		}
		x.NextRound, x.Lease = "", nil
		x.Rounds = append(x.Rounds, store.Round{N: x.NextN(), Kind: store.RoundValues, Agent: ReefAgent, StartedAt: b.Now().UTC()})
		return nil
	}))
	if err != nil {
		var wrong *store.WrongStateError
		if errors.As(err, &wrong) {
			return nil // it moved on meanwhile (withdrawn): nothing to do
		}
		return err
	}
	return b.putValues(ctx, r)
}

// valuesAgain makes a round that was cut from the beginning. It isn't queued for that: queued as a restart it would
// be an agent's.
func (b *Builder) valuesAgain(ctx context.Context, r store.Request, recovering bool) error {
	if recovering {
		if r.Interrupted+1 >= MaxInterruptions {
			return b.valuesOut(ctx, r.ID, whyValuesCut)
		}
		var err error
		if r, err = b.Store.Update(r.ID, func(x *store.Request) error {
			if x.State != store.Working || !valuesRound(*x) {
				return &store.WrongStateError{State: x.Shown(), Why: "not putting values in"}
			}
			x.Interrupted++
			return nil
		}); err != nil {
			return err
		}
	}
	return b.putValues(ctx, r)
}

// putValues commits the values of r that hold on top of its newest commit. What a person sets meanwhile is open by
// itself, as the files say something else.
func (b *Builder) putValues(ctx context.Context, r store.Request) error {
	ing, land, err := b.writeValues(ctx, r, nil)
	if err != nil {
		return err
	}
	if land == nil {
		return b.valuesOut(ctx, r.ID, whyNoValues)
	}
	end := b.Now().UTC()
	return b.toGating(ctx, r.ID, ing, func(x *store.Round) {
		x.EndedAt = &end
		x.Final = &store.FinalMessage{Summary: "The values that a person set.", Assumptions: []string{}, Overrides: []string{}, UnitsChanged: Units(ing.Changed)}
	}, false, func(x *store.Request) {
		x.Interrupted = 0
		land(x)
	})
}

// writeValues commits the values of r that hold on top of parent, its newest commit. prev are the units as they
// were before an agent's round made that one. land brings the values of the record in line with the new commit: for
// the write that saves the commit, as they can be others by then. It is nil when no value holds.
func (b *Builder) writeValues(ctx context.Context, r store.Request, prev map[string]*settable) (ing Ingested, land func(*store.Request), err error) {
	parent := lastCommit(r)
	in, err := b.valuesIn(ctx, r)
	if err != nil {
		return ing, nil, err
	}
	files, wrote, any := map[string][]byte{}, map[string]map[string]string{}, false
	for _, u := range in.units {
		kept, _ := in.lists[u].judge(in.lists[u].stand(in.lists[u].live(valuesOf(r, u)), nil))
		set, err := in.lists[u].list.Set(kept)
		if err != nil {
			return ing, nil, fmt.Errorf("the values of %s: %w", u, err)
		}
		for name, data := range set {
			files["units/"+u+"/"+name] = data
		}
		wrote[u], any = kept, any || len(kept) > 0
	}
	if !any || prev == nil && len(files) == 0 {
		return ing, nil, nil
	}
	if ing, err = b.WS.Replace(ctx, r.ID, parent, files); err != nil {
		return ing, nil, err
	}
	then, err := b.valuesIn(ctx, madeOf(r, ing.Commit))
	if err != nil {
		return ing, nil, err
	}
	return ing, func(x *store.Request) {
		vs := slices.Clone(x.Values)
		if ing.Commit != parent {
			x.Latest().ValuesBack = &store.ValuesBack{Flags: slices.Clone(r.Flags), Commit: parent, Had: hadTheirs(vs, in.lists)}
		}
		for u := range wrote {
			theirs := in.lists[u].stand(valuesOf(*x, u), prev[u])
			for i, v := range vs {
				if v.Unit == u {
					vs[i], theirs = theirs[0], theirs[1:]
				}
			}
		}
		x.Values = landed(r.Values, vs, in.lists, then.lists, wrote)
	}, nil
}

// madeOf is r as it is once its latest round has that commit.
func madeOf(r store.Request, commit string) store.Request {
	r.Rounds = slices.Clone(r.Rounds)
	r.Latest().Commit = commit
	r.Conflict, r.ConflictBase = "", ""
	return r
}

// valuesOnTop has the change that an agent's round made, ing, keep the values that a person set.
// land is for the write that saves the commit. Should it fail, the agent's change goes on alone: the values are open
// then, which the card says and an approval refuses, and nothing of a round that was paid is lost.
func (b *Builder) valuesOnTop(ctx context.Context, r store.Request, ing Ingested) (_ Ingested, land func(*store.Request), err error) {
	land = func(*store.Request) {}
	if len(r.Values) == 0 || ing.Commit == "" {
		return ing, land, nil
	}
	alone := func(err error) (Ingested, func(*store.Request), error) {
		if ctx.Err() != nil {
			return ing, nil, ctx.Err()
		}
		if e := b.WS.Back(ctx, r.ID, ing.Commit); e != nil {
			err = errors.Join(err, e)
		}
		b.Logf("builder: %s: the change of this round goes on without the values that a person set: %v", r.ID, err)
		return ing, func(*store.Request) {}, nil
	}
	prev := map[string]*settable{}
	for _, v := range r.Values {
		if prev[v.Unit] == nil {
			s, err := b.settable(ctx, lastCommit(r), v.Unit)
			if err != nil {
				return alone(err)
			}
			prev[v.Unit] = s
		}
	}
	made := madeOf(r, ing.Commit)
	var top Ingested
	if openDrawing(&r) != nil {
		top, err = b.valuesAsBefore(ctx, made, prev)
	} else {
		var l func(*store.Request)
		if top, l, err = b.writeValues(ctx, made, prev); l != nil {
			land = l
		}
	}
	if err != nil {
		return alone(err)
	}
	if top.Commit == "" || top.Commit == ing.Commit {
		return ing, land, nil
	}
	alones, lands := ing.Tree, land
	ing.Commit, ing.Tree = top.Commit, top.Tree
	return ing, func(x *store.Request) {
		lands(x)
		if v := x.Latest().ValuesBack; v != nil {
			v.Tree = alones
		}
	}, nil
}

// valuesAsBefore is that for a round for the drawing, which can be taken out again with its commit. It puts in no
// value that wasn't in, and the record stays as it is: both would be wrong for the change from before.
func (b *Builder) valuesAsBefore(ctx context.Context, r store.Request, prev map[string]*settable) (Ingested, error) {
	in, err := b.valuesIn(ctx, r)
	if err != nil {
		return Ingested{}, err
	}
	files := map[string][]byte{}
	for _, u := range in.units {
		vs, back := valuesOf(r, u), map[string]string{}
		kept, _ := in.lists[u].judge(vs)
		for _, v := range vs {
			_, ok := kept[v.ID]
			if was, had := prev[u].list.Find(v.ID); ok && had && isOf(v, was.Now) {
				back[v.ID] = was.Now
			}
		}
		set, err := in.lists[u].list.Set(back)
		if err != nil {
			return Ingested{}, fmt.Errorf("the values of %s: %w", u, err)
		}
		for name, data := range set {
			files["units/"+u+"/"+name] = data
		}
	}
	if len(files) == 0 {
		return Ingested{}, nil
	}
	return b.WS.Replace(ctx, r.ID, lastCommit(r), files)
}

// hadTheirs are those of vs of which the files in lists have a number of the person's already, with that in Over.
func hadTheirs(vs []store.SetValue, lists map[string]*settable) (out []store.SetValue) {
	for _, v := range vs {
		if s := lists[v.Unit]; s != nil {
			if now, ok := s.list.Find(v.ID); ok && isOf(v, now.Now) && now.Now != v.Was.Value {
				v.Over = now.Now
				out = append(out, v)
			}
		}
	}
	return out
}

// unland is now, the values as they are, once the commit that they went into is gone. had is hadTheirs of the one
// that is left: what a person wants stays as it is, and only how it stands to the files is another.
func unland(had, now []store.SetValue) (out []store.SetValue) {
	over := func(v store.SetValue) string {
		for _, h := range had {
			if h.Unit == v.Unit && h.ID == v.ID {
				return h.Over
			}
		}
		return ""
	}
	for _, v := range now {
		if v.Over = over(v); v.Back && v.Over == "" {
			continue // the change has nothing of theirs to take out
		}
		out = append(out, v)
	}
	for _, h := range had {
		if !slices.ContainsFunc(now, func(v store.SetValue) bool { return v.Unit == h.Unit && v.ID == h.ID }) {
			h.Value, h.Back, h.Agent = h.Was.Value, true, ""
			out = append(out, h)
		}
	}
	return out
}

// dropValues takes the commit with a person's values out of r, whose checks can't be run with it: the change from before
// it has a result of its own and is back in review, and an agent's own change is checked alone. False: there is no such commit.
func (b *Builder) dropValues(ctx context.Context, r store.Request) (bool, error) {
	l := r.Latest()
	if l == nil {
		return false, nil
	}
	if len(l.Gate) > 0 { // the checks of the change as it was, once more: that result stands
		if !flagged(r.Flags, store.FlagValuesOut) {
			return false, nil
		}
		_, err := b.Store.Transition(r.ID, store.Review, store.From(store.Gating, func(*store.Request) error { return nil }))
		return err == nil, err
	}
	to := l.ValuesBack
	if to == nil {
		return false, nil
	}
	if err := b.WS.Back(ctx, r.ID, to.Commit); err != nil {
		b.Logf("builder: %s: back to the change without the values: %v", r.ID, err) // the next round sets the branch anew
	}
	out := store.Flag{Kind: store.FlagValuesOut, Severity: store.Amber, Detail: whyValuesCheck}
	same := func(x *store.Request) error {
		if m := x.Latest(); m == nil || m.N != l.N || m.Commit != l.Commit {
			return &store.WrongStateError{State: x.Shown(), Why: "its checks are of another round now"}
		}
		x.Values, x.Interrupted = unland(to.Had, x.Values), 0
		return nil
	}
	if l.Kind != store.RoundValues {
		_, err := b.Store.Update(r.ID, func(x *store.Request) error {
			if x.State != store.Gating {
				return &store.WrongStateError{State: x.Shown(), Why: "not in its checks"}
			}
			if err := same(x); err != nil {
				return err
			}
			m := x.Latest()
			m.Commit, m.Tree, m.ValuesBack = to.Commit, to.Tree, nil
			x.Flags = addFlag(x.Flags, out)
			return nil
		})
		b.Wake()
		return err == nil, err
	}
	_, err := b.Store.Transition(r.ID, store.Review, store.From(store.Gating, func(x *store.Request) error {
		if err := same(x); err != nil {
			return err
		}
		x.Rounds = x.Rounds[:len(x.Rounds)-1]
		x.Flags = addFlag(slices.Clone(to.Flags), out)
		return nil
	}))
	if err != nil {
		return false, err
	}
	// The next round gets its number.
	return true, os.RemoveAll(b.roundDir(r.ID, l.N))
}

// valuesOut ends that round without a commit. The change before it goes through its checks once more, as a request
// gets back to review only from there, and no agent starts by itself after them.
func (b *Builder) valuesOut(ctx context.Context, id, why string) error {
	return b.toReviewOn(ctx, id, store.Flag{Kind: store.FlagValuesOut, Severity: store.Amber, Detail: why})
}

// stayFlags are those of the flags before a round for values that the round says nothing new of: they are of the
// agent's round, or ask for a look that nobody took yet.
func stayFlags(before []store.Flag) (out []store.Flag) {
	for _, f := range before {
		switch f.Kind {
		case store.FlagRefusedChange, store.FlagSkipped, store.FlagTimedOut, store.FlagOverBudget, store.FlagUnchecked, store.FlagRunnerFailed, store.FlagRebaseMoved:
			out = append(out, f)
		}
	}
	return out
}

// landed is vs once a commit, which lists were read from, has the texts in wrote, by unit and ID. What was taken
// back goes off the list. A limit is now as the commit has it, which the person saw to: else a start value would
// be set aside when they take the limit back. read is what was written, over the files in before: one of those that
// vs lacks was taken back meanwhile. The commit has it, so it is on its way back.
func landed(read, vs []store.SetValue, before, lists map[string]*settable, wrote map[string]map[string]string) []store.SetValue {
	vs = slices.Clone(vs)
	for _, v := range read {
		text, ok := wrote[v.Unit][v.ID]
		if !ok || slices.ContainsFunc(vs, func(x store.SetValue) bool { return x.Unit == v.Unit && x.ID == v.ID }) {
			continue
		}
		if was, _ := before[v.Unit].list.Find(v.ID); was.Now != text {
			v.Value, v.Over, v.Back, v.Agent = was.Now, text, true, ""
			v.Was.Value = was.Now
			vs = append(vs, v)
		}
	}
	kept := map[string]map[string]string{}
	for u, s := range lists {
		kept[u], _ = s.judge(valuesOf(store.Request{Values: vs}, u))
	}
	var out []store.SetValue
	for _, v := range vs {
		text, ok := kept[v.Unit][v.ID]
		if !ok {
			out = append(out, v)
			continue
		}
		now, _ := lists[v.Unit].list.Find(v.ID)
		switch {
		case now.Now == text && v.Back:
			continue
		case now.Now == text:
			v.Over = ""
		case now.Now == wrote[v.Unit][v.ID]: // and they set another one since
			v.Over = now.Now
		}
		v.Was.Min, v.Was.Max = now.Min, now.Max
		out = append(out, v)
	}
	return out
}

// inChange is how the values that a person set stand to the files of a request's newest commit.
type inChange struct {
	units []string // those of the change that have such values
	lists map[string]*settable
	open  []store.SetValue // they hold, and the files say something else
	in    []keptValue      // the files have them
	aside []api.AsideName
	still []store.SetValue // aside, and the files have the person's number all the same
	over  string           // why a card can't show them all, or ""
}

func (b *Builder) valuesIn(ctx context.Context, r store.Request) (inChange, error) {
	out := inChange{lists: map[string]*settable{}}
	if len(r.Values) == 0 {
		return out, nil
	}
	commit := lastCommit(r)
	units, err := b.valueUnits(ctx, r, commit)
	if err != nil {
		return out, err
	}
	for _, u := range unitsOf(r, units) {
		vs := valuesOf(r, u)
		if len(vs) == 0 {
			continue
		}
		s, err := b.offered(ctx, units, commit, u)
		if err != nil {
			return out, err
		}
		out.units, out.lists[u] = append(out.units, u), s
		vs = s.stand(s.live(vs), nil)
		kept, aside := s.judge(vs)
		var hold []store.SetValue
		for _, v := range vs {
			text, ok := kept[v.ID]
			if !ok {
				why, still := s.asideWhy(v, aside[v.ID])
				out.aside = append(out.aside, api.AsideName{Unit: u, ID: v.ID, Why: why})
				if still {
					v.Aside = why
					out.still = append(out.still, v)
				}
				continue
			}
			hold = append(hold, v)
			if now, _ := s.list.Find(v.ID); now.Now != text {
				out.open = append(out.open, v)
			} else if !v.Back {
				out.in = append(out.in, keptValue{v, now})
			}
		}
		if n, most := tagsOf(hold), cardRows(len(units)); n > most && out.over == "" {
			out.over = fmt.Sprintf("a person set values of %d tags and alarms in the unit %s, and the card shows %d of a unit when a change touches %d units. Take some of them back", n, u, most, len(units))
		}
	}
	return out, nil
}

// cardRows is how many tags and alarms of a unit the card lists for a change of that many units. What is approved
// is what it shows.
func cardRows(units int) int { return min(maxStandsRows, maxStandsCard/max(1, units)) }

// openText names the values that an approval would leave out.
func openText(open []store.SetValue) string {
	const most = 5
	names := ""
	for i, v := range open[:min(most, len(open))] {
		if i > 0 {
			names += ", "
		}
		names += inQuotesTo(v.ID, maxStandsName) + " of " + v.Unit
		if v.Back {
			names += " (taken back)"
		}
	}
	if n := len(open) - most; n > 0 {
		names += fmt.Sprintf(" and %d more", n)
	}
	back := 0
	for _, v := range open {
		if v.Back {
			back++
		}
	}
	switch {
	case back == len(open) && back == 1:
		return "the change still has a value that a person took back: " + names + ". Put the values in once more, and the number from before is back"
	case back == len(open):
		return fmt.Sprintf("the change still has %d values that a person took back: %s. Put the values in once more, and the numbers from before are back", back, names)
	case back > 0:
		return fmt.Sprintf("%d values that a person set or took back aren't so in the change yet: %s. Put them in", len(open), names)
	case len(open) == 1:
		return "a value that a person set isn't in the change yet: " + names + ". Put it in, or take it back"
	}
	return fmt.Sprintf("%d values that a person set aren't in the change yet: %s. Put them in, or take them back", len(open), names)
}

// approvesValues says why the change that r's card shows can't be approved for the values that a person set, and which
// of them it has. It holds for r's commit and ValuesVersion alone.
func (b *Builder) approvesValues(ctx context.Context, r store.Request) ([]store.SetValue, error) {
	in, err := b.valuesIn(ctx, r)
	if err != nil {
		return nil, err
	}
	switch {
	case len(in.open) > 0:
		return nil, &store.WrongStateError{State: r.Shown(), Why: openText(in.open)}
	case in.over != "":
		return nil, &store.WrongStateError{State: r.Shown(), Why: in.over}
	}
	var has []store.SetValue
	for _, v := range in.in {
		has = append(has, v.SetValue)
	}
	return append(has, in.still...), nil
}

// valuesMoved says what of the values that the approval of r stands for isn't in the files at commit, which is the
// change on newer main, or "".
func (b *Builder) valuesMoved(ctx context.Context, r store.Request, base, commit string) (string, error) {
	if len(r.Values) == 0 {
		return "", nil
	}
	r.Base, r.Rounds = base, append(slices.Clone(r.Rounds), store.Round{Commit: commit})
	in, err := b.valuesIn(ctx, r)
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if err != nil {
		b.Logf("builder: %s: the values that a person set, on newer main: %v", r.ID, err)
		return "the values that a person set couldn't be read again", nil
	}
	if len(in.open) > 0 {
		return openText(in.open), nil
	}
	if r.Decision != nil {
		for _, v := range r.Decision.Values {
			if v.Aside != "" {
				continue // it didn't fit when it was approved
			}
			if !slices.ContainsFunc(in.in, func(k keptValue) bool { return k.Unit == v.Unit && k.ID == v.ID && k.Value == v.Value }) {
				return "a value that a person set doesn't fit it any more: " + inQuotesTo(v.ID, maxStandsName) + " of " + v.Unit, nil
			}
		}
	}
	return "", nil
}

// state is what the card says of them.
func (in inChange) state() *api.ValuesState {
	return &api.ValuesState{Open: len(in.open), Aside: in.aside}
}

// setSources says of each value in units that a person set that it is theirs, in place of what the agent said of its
// own number. names are the rows of units, by unit.
func (in inChange) setSources(units []api.StandsOn, names [][]standsName) []api.StandsOn {
	units = slices.Clone(units) // they are kept for the next card
	for i := range units {
		units[i].Values = slices.Clone(units[i].Values)
	}
	for _, v := range in.in {
		u := slices.IndexFunc(units, func(u api.StandsOn) bool { return u.Unit == v.Unit })
		if u < 0 {
			continue
		}
		for r, n := range names[u] {
			if n.kind != v.in.Kind || n.name != v.in.Name || !slices.Contains(n.keys, v.in.Key) {
				continue
			}
			row, key := &units[u].Values[r], shownName(v.in.Key)
			at := v.At
			sources := []api.StandsSource{{Keys: []string{key}, From: api.FromSet, By: v.By, At: &at, Was: v.Was.Value}}
			for _, s := range row.Sources {
				if s.Keys == nil { // for all
					for _, k := range n.keys {
						s.Keys = append(s.Keys, shownName(k))
					}
				}
				s.Keys = slices.DeleteFunc(slices.Clone(s.Keys), func(k string) bool { return k == key })
				if len(s.Keys) > 0 {
					sources = append(sources, s)
				}
			}
			row.Sources = sources
		}
	}
	return units
}
