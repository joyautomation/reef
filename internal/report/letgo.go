package report

import (
	"context"
	"time"

	"github.com/joyautomation/reef/internal/api"
	"github.com/joyautomation/reef/internal/contract"
	"github.com/joyautomation/reef/internal/goahead"
	"github.com/joyautomation/reef/internal/rollout"
)

// An instance that is told to let go of a unit says in each report whether it has: a Claim, or why not. Another instance
// starts the unit by that word, so it counts only when the newest reports leave no doubt. It is kept in memory alone: after a
// start of this Reef it has to be said anew.

// claimApart is how long a claim must have been said without a break. A serve that starts a unit again by itself lets go of
// everything that shows it for a moment in between, and a single look could fall into that.
const claimApart = 10 * time.Second

// heardClaim is a claim of the last report.
type heardClaim struct {
	Claim
	since time.Time // when the first report of those in a row that have it was here
	sure  bool      // they go over claimApart
}

// claimsIn are the claims of p, the report after e's, which began to come at came and was read at at. One goes on from the
// report before only when no other can have been in between, and when nothing but the time differs: a unit that ran again
// has another copy.
//
// Only our own clock counts, by its reading that nobody can set. The time between two reports is taken from the end of the
// first to the beginning of the second.
func (e entry) claimsIn(p Report, came, at time.Time) map[string]heardClaim {
	var out map[string]heardClaim
	next := e.Report.Boot == p.Boot && e.Report.Seq+1 == p.Seq && e.Report.Obeys == p.Obeys
	for _, l := range p.Leaves {
		if l.Claim == nil || p.runs(l.Unit) {
			continue
		}
		c := heardClaim{Claim: *l.Claim, since: at}
		if was, ok := e.claims[l.Unit]; ok && next && was.same(c.Claim) {
			c.since = was.since
			c.sure = came.Sub(was.since) >= claimApart
		}
		if out == nil {
			out = map[string]heardClaim{}
		}
		out[l.Unit] = c
	}
	return out
}

func (c Claim) same(o Claim) bool {
	return c.Values == o.Values && c.Clean == o.Clean && c.At.Equal(o.At)
}

// runs: p says that the unit runs there.
func (p Report) runs(unit string) bool {
	for _, u := range p.Units {
		if u.Unit == unit {
			return u.Commit != ""
		}
	}
	return false
}

// forgetClaims is for a report of the instance that came and wasn't taken: nobody knows what it would have said, nor whether
// it was from the same machine as the others.
func (b *Book) forgetClaims(instance string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if e, ok := b.last[instance]; ok {
		e.claims = nil
		b.last[instance] = e
	}
}

// LetGo is how far the instance is with each unit that the newest go-ahead orders away from it, by unit. An error when that
// go-ahead can't be read: what an older one had says nothing then.
func (b *Book) LetGo(ctx context.Context, instance string) (map[string]rollout.LetGo, error) {
	sg, err := b.Signed(ctx)
	if err != nil {
		return nil, err
	}
	b.mu.Lock()
	now, e := b.now(), b.last[instance]
	b.mu.Unlock()
	out := map[string]rollout.LetGo{}
	for _, m := range sg.Moves {
		if m.From == instance && m.State == goahead.Ordered {
			g := e.letGo(m.Unit, now, sg)
			g.Order = sg.Hash
			out[m.Unit] = g
		}
	}
	return out, nil
}

func (e entry) letGo(unit string, now time.Time, sg Signed) rollout.LetGo {
	p := e.Report
	how, _ := e.heard(now)
	switch {
	case e.newer:
		return rollout.LetGo{Why: rollout.LetGoUnread}
	case how != api.HeardNow:
		return rollout.LetGo{Why: rollout.LetGoSilent}
	case e.isTwice(now):
		return rollout.LetGo{Why: rollout.LetGoTwice}
	case p.Obeys != Obeys{Term: sg.Term, Number: sg.Number, Hash: sg.Hash}:
		return rollout.LetGo{Why: rollout.LetGoBehind}
	case p.State != OK && p.State != Trouble: // Trouble is only that nothing newer comes
		return rollout.LetGo{Why: rollout.LetGoStopped}
	}
	for _, l := range p.Leaves {
		if l.Unit != unit {
			continue
		}
		if l.Claim == nil {
			return rollout.LetGo{Why: rollout.LetGoNo, Code: l.Why}
		}
		if p.runs(unit) {
			return rollout.LetGo{Why: rollout.LetGoNo, Code: contract.NoClaimRuns}
		}
		g := rollout.LetGo{Values: l.Claim.Values, At: l.Claim.At, Clean: l.Claim.Clean, Counts: e.claims[unit].sure}
		if !g.Counts {
			g.Why = rollout.LetGoOnce
		}
		return g
	}
	return rollout.LetGo{Why: rollout.LetGoUnsaid}
}
