package unitmoves

import (
	"fmt"
	"slices"

	"github.com/joyautomation/reef/internal/goahead"
)

// An instance that is told to let go of a unit can say that it has, and the unit then starts elsewhere. A machine that was
// joined anew under the old name runs no controller of the unit either, and its word proves nothing: the old machine may run
// it still. So the note keeps whether this state folder itself had the unit when the order came. It is worked out once, before
// the order is obeyed: afterwards the unit is off the records that say it.

// Box is the instance whose state folder it is.
type Box struct {
	Name string
	// Had reports whether this state folder had the unit, by its own records and never by a go-ahead, which also names a new
	// machine under an old name. What can't be read is no. Nil: nobody here can tell.
	Had func(unit string) bool
}

// here is note.Here for the last of rs. An answer goes with one order: it is kept as long as each go-ahead has that, whatever
// the records say later, and one that comes after the unit was back here is worked out anew.
func (b Box) here(was note, rs []goahead.Record) map[string]bool {
	moves, here := was.Moves, was.Here
	for _, r := range rs {
		next := map[string]bool{}
		for _, m := range r.Moves {
			if m.From != b.Name || m.State != goahead.Ordered {
				continue
			}
			if has(moves, m) {
				next[m.Unit] = here[m.Unit]
			} else {
				next[m.Unit] = b.Had != nil && b.Had(m.Unit)
			}
		}
		moves, here = r.Moves, next
	}
	return here
}

// has reports whether ms order m's unit away from the same instance as m does. To whom doesn't matter: the unit wasn't back here
// in between.
func has(ms []goahead.Move, m goahead.Move) bool {
	return slices.ContainsFunc(ms, func(x goahead.Move) bool {
		return x.Unit == m.Unit && x.From == m.From && x.State == goahead.Ordered
	})
}

// NoMemory is what a person can do for a unit that this state folder didn't have: instance can't say that it let go of it.
func NoMemory(unit, instance string) string {
	return fmt.Sprintf("by its state folder %[1]s didn't run on %[2]s when that was ordered. Another machine with the name %[2]s may run it still. "+
		"What to do: put %[1]s back on %[2]s in system.yaml", unit, instance)
}

// WasHere reports whether this state folder had unit when it was told to let go of it. An error counts as no.
func WasHere(state, unit string) (bool, error) {
	n, err := read(state)
	return n.Here[unit], err
}
