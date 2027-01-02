package rollout

import "time"

// LetGo is what an instance says of a unit that the newest go-ahead orders away from it.
type LetGo struct {
	// Counts: it has let go of the unit, so another instance can be given it, by the go-ahead after Order. Else Why is why not.
	Counts bool
	Why    LetGoWhy
	// Code is the instance's own reason with LetGoNo: a contract.NoClaim value, or one that a newer Reef has.
	Code  string
	Order string // the hash of that go-ahead
	// Of its claim, also of one that doesn't count yet: the hash of the saved values or goahead.NoValues, when they were saved,
	// and whether the unit's controller ended by itself.
	Values string
	At     time.Time
	Clean  bool
}

// LetGoWhy is why its word doesn't count.
type LetGoWhy string

const (
	LetGoSilent  LetGoWhy = "silent"  // it wasn't heard lately, or not since this Reef started
	LetGoUnread  LetGoWhy = "unread"  // its last report is in a newer form
	LetGoTwice   LetGoWhy = "twice"   // two programs report as it
	LetGoBehind  LetGoWhy = "behind"  // it obeys another go-ahead than the newest
	LetGoStopped LetGoWhy = "stopped" // it waits for a person, or refuses a go-ahead
	LetGoUnsaid  LetGoWhy = "unsaid"  // it says nothing of the unit yet: neither a yes nor a no
	LetGoNo      LetGoWhy = "no"      // it says that it can't, by Code
	LetGoOnce    LetGoWhy = "once"    // it says so, and hasn't for long enough
)
