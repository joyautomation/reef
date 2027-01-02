package report

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"
	"unsafe"

	"github.com/joyautomation/reef/internal/contract"
	"github.com/joyautomation/reef/internal/goahead"
	"github.com/joyautomation/reef/internal/rollout"
)

var saved = time.Date(2026, 12, 9, 11, 0, 0, 0, time.UTC)

// ordering is a desk whose newest go-ahead orders pump from b to c.
func ordering(t *testing.T) *desk {
	d := newDesk(t)
	d.signed.Term, d.signed.Hash = 1, hash
	d.signed.Moves = []goahead.Move{{Unit: "pump", From: "b", To: "c", State: goahead.Ordered}}
	return d
}

// gone is a report of b that it has let go of pump.
func gone(seq uint64) Report {
	p := good(seq)
	p.Units = p.Units[1:]
	p.Leaves = []Leave{{Unit: "pump", Claim: &Claim{Values: hash, At: saved}}}
	return p
}

// comes takes p, which began to come this long after the one before and was read at once.
func (d *desk) comes(after time.Duration, p any) {
	d.t.Helper()
	d.at = d.at.Add(after - 2*time.Second) // send adds these
	if got := d.send("b", p); got != http.StatusNoContent {
		d.t.Fatalf("the report gets %d", got)
	}
}

func (d *desk) pump() rollout.LetGo {
	d.t.Helper()
	all, err := d.LetGo(context.Background(), "b")
	if err != nil || len(all) != 1 {
		d.t.Fatalf("%+v %v", all, err)
	}
	g := all["pump"]
	if g.Counts != (g.Why == "") || g.Order != d.signed.Hash {
		d.t.Errorf("%+v", g)
	}
	return g
}

func (d *desk) is(why rollout.LetGoWhy, when string) {
	d.t.Helper()
	if g := d.pump(); g.Why != why {
		d.t.Errorf("%s: %q, want %q", when, g.Why, why)
	}
}

func TestWhenAClaimCounts(t *testing.T) {
	d := ordering(t)
	d.is(rollout.LetGoSilent, "never heard")
	d.comes(2*time.Second, gone(1))
	d.is(rollout.LetGoOnce, "the first")
	d.at = d.at.Add(20 * time.Second)
	d.is(rollout.LetGoOnce, "the first, some time later")
	d.comes(15*time.Second, gone(2))
	if g := d.pump(); !g.Counts || g.Values != hash || !g.At.Equal(saved) || g.Clean {
		t.Errorf("the second: %+v", g)
	}
	d.comes(5*time.Second, gone(3))
	d.is("", "the third")
	d.at = d.at.Add(silentAfter)
	d.is(rollout.LetGoSilent, "nothing came since")

	// Only what the newest go-ahead orders away from b is asked for.
	d.signed.Moves = append(d.signed.Moves, goahead.Move{Unit: "tank", From: "c", To: "b", State: goahead.Ordered},
		goahead.Move{Unit: "well", From: "b", To: "c", State: goahead.Released, Order: hash, Values: goahead.NoValues})
	d.pump()
	// One that can't be read says nothing, and what was known of the one before doesn't either.
	d.News(context.Background())
	d.err = errors.New("git is broken")
	if all, err := d.LetGo(context.Background(), "b"); !errors.Is(err, d.err) || all != nil {
		t.Errorf("%+v %v", all, err)
	}
}

// Each of these comes between a claim and the next one, 15 s after it, or is what the next one has otherwise.
func TestWhatStartsAClaimAnew(t *testing.T) {
	other := strings.Repeat("c", 32)
	no := func(p *Report) { p.Leaves = []Leave{{Unit: "pump", Why: contract.NoClaimStranger}} }
	for name, c := range map[string]struct {
		apart   time.Duration // 0: 15 s
		between any           // comes 2 s after the first
		next    func(p *Report)
		want    rollout.LetGoWhy
	}{
		"nothing":                  {},
		"just long enough":         {apart: 10 * time.Second},
		"too soon":                 {apart: 10*time.Second - time.Millisecond, want: rollout.LetGoOnce},
		"another claim between":    {between: gone(2)},
		"it can't say it":          {next: no, want: rollout.LetGoNo},
		"it says nothing of it":    {next: func(p *Report) { p.Leaves = nil }, want: rollout.LetGoUnsaid},
		"it says it of another":    {next: func(p *Report) { p.Leaves[0].Unit = "well" }, want: rollout.LetGoUnsaid},
		"it runs there":            {next: func(p *Report) { p.Units = good(1).Units }, want: rollout.LetGoNo},
		"it is down there":         {next: func(p *Report) { p.Units = append(p.Units, Unit{Unit: "pump"}) }},
		"another start":            {next: func(p *Report) { p.Boot = other }, want: rollout.LetGoOnce},
		"other values":             {next: func(p *Report) { p.Leaves[0].Claim.Values = strings.Repeat("d", 64) }, want: rollout.LetGoOnce},
		"saved anew":               {next: func(p *Report) { p.Leaves[0].Claim.At = saved.Add(time.Second) }, want: rollout.LetGoOnce},
		"ended otherwise":          {next: func(p *Report) { p.Leaves[0].Claim.Clean = true }, want: rollout.LetGoOnce},
		"one was lost between":     {next: func(p *Report) { p.Seq++ }, want: rollout.LetGoOnce},
		"another go-ahead":         {next: func(p *Report) { p.Obeys = Obeys{1, 41, strings.Repeat("e", 64)} }, want: rollout.LetGoBehind},
		"the same number":          {next: func(p *Report) { p.Obeys.Hash = strings.Repeat("e", 64) }, want: rollout.LetGoBehind},
		"another term":             {next: func(p *Report) { p.Obeys.Term = 2 }, want: rollout.LetGoBehind},
		"it waits for a person":    {next: func(p *Report) { p.State = Waiting }, want: rollout.LetGoStopped},
		"it refuses a go-ahead":    {next: func(p *Report) { p.State = Refused }, want: rollout.LetGoStopped},
		"it can't get a newer one": {next: func(p *Report) { p.State = Trouble }},
		"no form of a report":      {between: "x", want: rollout.LetGoOnce},
		"a newer form":             {between: `{"v": 2}`, want: rollout.LetGoOnce},
		"late":                     {between: gone(1), want: rollout.LetGoOnce},
	} {
		t.Run(name, func(t *testing.T) {
			d := ordering(t)
			d.comes(2*time.Second, gone(1))
			if c.apart == 0 {
				c.apart = 15 * time.Second
			}
			p := gone(2)
			if c.between != nil {
				d.send("b", c.between)
				c.apart -= 2 * time.Second
				if q, ok := c.between.(Report); ok && q.Seq == 2 {
					p.Seq = 3
				}
			}
			if c.next != nil {
				c.next(&p)
			}
			d.comes(c.apart, p)
			d.is(c.want, "the next")
		})
	}
}

// It said no, or nothing, in between: the time before that isn't counted.
func TestAClaimThatWentAwayStartsAnew(t *testing.T) {
	code := map[string]string{"no": contract.NoClaimHeld, "a claim, and it runs": contract.NoClaimRuns}
	for name, said := range map[string][]Leave{"no": {{Unit: "pump", Why: contract.NoClaimHeld}}, "nothing": nil, "a claim, and it runs": nil} {
		d := ordering(t)
		d.comes(2*time.Second, gone(1))
		d.comes(15*time.Second, gone(2))
		d.is("", "before")
		p := gone(3)
		if p.Leaves = said; name == "a claim, and it runs" {
			p.Leaves, p.Units = gone(3).Leaves, good(3).Units
		}
		d.comes(5*time.Second, p)
		if g := d.pump(); g.Counts || g.Code != code[name] {
			t.Errorf("%s: %+v", name, g)
		}
		d.comes(5*time.Second, gone(4))
		d.is(rollout.LetGoOnce, name+", and then the claim")
		d.comes(5*time.Second, gone(5))
		d.is(rollout.LetGoOnce, name+", 5 s after that")
		d.comes(5*time.Second, gone(6))
		d.is("", name+", 10 s after that")
	}
}

// The first go-ahead's word is none for the next one, which orders the same again.
func TestAClaimIsForOneGoAhead(t *testing.T) {
	d := ordering(t)
	d.comes(2*time.Second, gone(1))
	d.comes(15*time.Second, gone(2))
	d.signed.Number, d.signed.Hash = 43, strings.Repeat("e", 64)
	d.is(rollout.LetGoBehind, "a newer one has landed")
	p := gone(3)
	p.Obeys = Obeys{1, 43, d.signed.Hash}
	d.comes(15*time.Second, p)
	d.is(rollout.LetGoOnce, "it obeys that one")
}

func TestNoClaimFromBeforeAStartOrOfTwo(t *testing.T) {
	d := ordering(t)
	d.comes(2*time.Second, gone(1))
	d.comes(15*time.Second, gone(2))
	d.is("", "before")
	d.open()
	d.is(rollout.LetGoSilent, "the builder's Reef started again")
	d.comes(15*time.Second, gone(3))
	d.is(rollout.LetGoOnce, "the first since")
	d.comes(15*time.Second, gone(4))
	d.is("", "the second since")
	d.send("b", `{"v": 2}`)
	d.is(rollout.LetGoUnread, "a newer form")

	p := gone(1)
	p.Boot = strings.Repeat("c", 32)
	d.comes(2*time.Second, p)
	d.comes(2*time.Second, gone(6)) // the one before is there still
	d.comes(15*time.Second, gone(7))
	d.is(rollout.LetGoTwice, "two report as b")
}

// Only the clock counts that nobody can set, from the end of one report to the beginning of the next.
func TestTheTimeBetweenTwoClaims(t *testing.T) {
	start := time.Now()
	// at is a time so long after start by each clock. The second word of a Time is its reading of the monotonic one.
	at := func(wall, mono time.Duration) time.Time {
		x := start.Add(wall)
		(*[2]int64)(unsafe.Pointer(&x))[1] += int64(mono - wall)
		if x.Sub(start) != mono || x.Round(0).Sub(start.Round(0)) != wall {
			t.Fatal("a Time isn't made as this test thinks")
		}
		return x
	}
	first := entry{Report: gone(1)}
	first.claims = entry{}.claimsIn(first.Report, start.Add(-20*time.Second), start) // it took 20 s to come
	for name, c := range map[string]struct {
		came, read time.Time
		want       bool
	}{
		"as it is":                  {at(10*time.Second, 10*time.Second), at(11*time.Second, 11*time.Second), true},
		"the clock was set forward": {at(time.Hour, 5*time.Second), at(time.Hour, 5*time.Second), false},
		"the clock was set back":    {at(-time.Hour, 10*time.Second), at(-time.Hour, 10*time.Second), true},
		"the second was slow":       {at(5*time.Second, 5*time.Second), at(15*time.Second, 15*time.Second), false},
	} {
		if got := first.claimsIn(gone(2), c.came, c.read)["pump"].sure; got != c.want {
			t.Errorf("%s: %v", name, got)
		}
	}

	// And through the book, whose clock goes on while it asks for the newest go-ahead.
	d := ordering(t)
	signed, slow := d.Signed, 8*time.Second
	d.Signed = func(ctx context.Context) (Signed, error) { d.at = d.at.Add(slow); return signed(ctx) }
	d.comes(2*time.Second, gone(1))
	d.comes(5*time.Second, gone(2))
	d.Signed = signed
	d.is(rollout.LetGoOnce, "5 s between them, and 8 s to read the second")
}

// A second machine has the same token, and the unit runs there or can't be let go of. Its report isn't read, and the numbers of
// the first one follow on each other all the same. Each such report starts the time anew.
func TestAReportThatIsNotReadStartsAClaimAnew(t *testing.T) {
	for name, c := range map[string]struct {
		after  time.Duration
		err    error // of the go-ahead
		seq    uint64
		boot   string
		status int
	}{
		"within a second of the other": {after: 500 * time.Millisecond, seq: 1, boot: strings.Repeat("c", 32), status: http.StatusTooManyRequests},
		"the builder's own trouble":    {after: 5 * time.Second, err: errors.New("git can't be run"), seq: 1, boot: strings.Repeat("c", 32), status: http.StatusInternalServerError},
		"late, as from a snapshot":     {after: 5 * time.Second, seq: 2, boot: boot, status: http.StatusConflict},
	} {
		t.Run(name, func(t *testing.T) {
			d := ordering(t)
			d.comes(2*time.Second, gone(1))
			d.comes(15*time.Second, gone(2))
			d.is("", "before")
			for seq := uint64(3); seq < 6; seq++ { // it comes after each one
				other := good(c.seq)
				other.Boot = c.boot
				d.at, d.err = d.at.Add(c.after-2*time.Second), c.err // send adds these
				if got := d.send("b", other); got != c.status {
					t.Fatalf("it gets %d", got)
				}
				d.err = nil
				if g := d.pump(); g.Counts {
					t.Error("it counts after that")
				}
				d.comes(15*time.Second, gone(seq))
				d.is(rollout.LetGoOnce, "the next")
			}
			d.comes(15*time.Second, gone(6))
			d.is("", "when the other one is gone")
		})
	}
}
