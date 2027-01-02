package serve

// The word of this instance that it has let go of a unit: no controller of it runs on this machine, and what it saved last is
// copied. Another instance starts the unit by it, so each doubt is a no. It is worked out anew each time and kept nowhere.
//
// It only looks. It ends no process, and makes no copy: that is Release.

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"golang.org/x/sys/unix"

	"github.com/joyautomation/reef/internal/contract"
	"github.com/joyautomation/reef/internal/reconcile"
)

// Ran reports whether a run of unit was ever noted in the state folder, by a record that can be read.
func Ran(state, unit string) bool {
	run, err := (&NautHost{StateDir: state}).lastRun(unit)
	return err == nil && run != ""
}

// NoClaim is why there is no claim.
type NoClaim struct {
	Code string // a contract.NoClaim value
	Err  error  // what a person can do about it
	// Hangs: the look has stood at one process, or at none, for so long that a person has to see to that one. The same code without it
	// comes first.
	Hangs bool
}

func (e *NoClaim) Error() string { return e.Err.Error() }

func (e *NoClaim) Unwrap() error { return e.Err }

func noClaim(code, format string, a ...any) error {
	return &NoClaim{Code: code, Err: fmt.Errorf(format, a...)}
}

// startCount has the starts of a unit that are under way, and all that there were.
type startCount struct{ now, all int }

// starting is for the caller that has h.mu, and startOver for the one that hasn't.
func (h *NautHost) starting(unit string) {
	if h.starts == nil {
		h.starts = map[string]startCount{}
	}
	c := h.starts[unit]
	h.starts[unit] = startCount{c.now + 1, c.all + 1}
}

func (h *NautHost) startOver(unit string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	c := h.starts[unit]
	h.starts[unit] = startCount{c.now - 1, c.all}
}

// down gives the count of unit's starts, or an error when it runs or is about to.
func (h *NautHost) down(unit string) (int, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	c := h.starts[unit]
	if _, runs := h.units[unit]; runs || c.now > 0 {
		return c.all, noClaim(contract.NoClaimRuns, "%s runs here, or is being started", unit)
	}
	return c.all, nil
}

// Claim is what unit left here, once nothing of it runs on this machine any more. The error is a *NoClaim.
//
// A start and a claim can't cross: a start is counted under h.mu before it does anything, and the count is the same before and
// after all that is looked at here. Nothing is locked meanwhile, since a start can take as long as an export does.
func (h *NautHost) Claim(unit string) (reconcile.Released, error) {
	none := reconcile.Released{}
	before, err := h.down(unit)
	if err != nil {
		return none, err
	}
	rel, err := h.claim(unit)
	testHookStep("looked")
	if after, _ := h.down(unit); before != after {
		return none, noClaim(contract.NoClaimRuns, "%s was being started meanwhile", unit)
	}
	return rel, err
}

func (h *NautHost) claim(unit string) (reconcile.Released, error) {
	none := reconcile.Released{}
	// Our own lock first: this state folder's last run, and whatever it started. It is let go of at once: the look can take
	// long, and a start needs the lock.
	l := h.lock(unit)
	lf, err := openLock(l.Path)
	if err != nil {
		return none, noClaim(contract.NoClaimHeld, "the lock of its runs can't be looked at: %w", h.plain(err))
	}
	ok, err := tryLock(lf)
	lf.Close()
	if err != nil {
		return none, noClaim(contract.NoClaimHeld, "the lock of its runs can't be looked at: %w", h.plain(err))
	} else if !ok {
		return none, noClaim(contract.NoClaimHeld, "a process that is left over from an earlier run of it still has the lock %s. What to do: run \"sudo fuser -v %[1]s\" to find it, and end it", l.Path)
	}
	// Then every process, and the lock that all state folders share after that: who starts one during the look has it.
	if err := h.look(unit); err != nil {
		return none, err
	}
	if err := h.nobodyHas(l.Shared); err != nil {
		return none, err
	}
	s := h.savedLock(unit)
	s.Lock()
	defer s.Unlock()
	run, err := h.lastRun(unit)
	if err != nil {
		return none, noClaim(contract.NoClaimNoCopy, "the record of its last run can't be read: %w", h.plain(err))
	}
	c := h.readReleased(unit, run)
	if c == nil || c.First || c.Damaged || c.At.IsZero() {
		return none, noClaim(contract.NoClaimNoCopy, "what it saved last isn't copied")
	}
	return c.released(), nil
}

// lookLimit is how long a look over all processes may take. A test shortens it.
var lookLimit = 3 * time.Second

// lookAt is the process that a look is at, and since when.
type lookAt = atomic.Pointer[spot]

type spot struct {
	pid   int // 0: at none, it lists them or asks for users
	since time.Time
}

// look is procs.lookFor with a limit: a process that waits for a dead disk or network folder can keep whoever reads of it
// waiting, for good. There is one look at a time, so no more than one waits so. The end of serve doesn't wait for it.
func (h *NautHost) look(unit string) error {
	stuck := func(l *lookAt) error {
		s := l.Load()
		switch {
		case s.pid == 0 && time.Since(s.since) < lookLimit:
			return cantLook("the look at the processes of this machine isn't over. It goes on")
		case s.pid == 0:
			return &NoClaim{contract.NoClaimCantLook, fmt.Errorf("the look at the processes of this machine isn't over, and for %s it has waited for this machine to list them or to say whose they are. What to do: if this is still said in a few minutes, restart reef serve", time.Since(s.since).Round(time.Second)), true}
		case time.Since(s.since) < lookLimit: // the next one may be where it is a moment later: nothing is wrong with this one
			return cantLook("the look at the processes of this machine isn't over yet. It is at pid %d now, and goes on", s.pid)
		}
		return &NoClaim{contract.NoClaimCantLook, fmt.Errorf("the look at the processes of this machine isn't over: pid %d hasn't said for %s what it is. It can wait for a disk or a network folder that doesn't answer. What to do: see what it is (\"ls -l /proc/%[1]d/cwd\"), and end it or bring back what it waits for. If pid %[1]d has ended and this is still said, Reef itself waits for a folder that pid %[1]d was told: bring that folder back, or restart reef serve", s.pid, time.Since(s.since).Round(time.Second)), true}
	}
	at := new(lookAt)
	at.Store(&spot{since: time.Now()})
	if was := h.looking.Load(); was != nil || !h.looking.CompareAndSwap(nil, at) {
		if was == nil {
			was = at
		}
		return stuck(was)
	}
	done := make(chan error, 1)
	d := procs(procAt)
	go func() {
		err := d.lookFor(unit, at)
		h.looking.Store(nil)
		done <- err
	}()
	t := time.NewTimer(lookLimit)
	defer t.Stop()
	var ending <-chan struct{}
	if h.Ctx != nil {
		ending = h.Ctx.Done()
	}
	select {
	case err := <-done:
		return err
	case <-ending:
		return noClaim(contract.NoClaimCantLook, "the look was given up: %w", contract.ErrCutOff)
	case <-t.C:
		return stuck(at)
	}
}

// unlocked are the units that this serve has without the lock that all state folders share, by its controller or by the serve.
func (h *NautHost) unlocked() []string {
	out := h.Sup.Unlocked()
	h.mu.Lock()
	defer h.mu.Unlock()
	for u, o := range h.shared {
		if !o.has.Load() {
			out = append(out, "unit:"+u)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// nobodyHas is nil when no run of any state folder on this machine holds the lock at path. It takes the lock alone and lets go
// of it at once: a run that starts waits only a moment for it (waitShared), and would go on without it.
func (h *NautHost) nobodyHas(path string) error {
	if path == "" {
		return noClaim(contract.NoClaimNoLock, "this system has no id, so a controller that another reef serve on this machine left running can't be told")
	}
	if runs := h.unlocked(); len(runs) > 0 {
		return noClaim(contract.NoClaimNoLock, "%s runs without the lock in %s that shows it to every reef serve on this machine. %s", strings.Join(runs, ", "), filepath.Dir(path), lockCure(h.lock(strings.TrimPrefix(runs[0], "unit:")).Shared))
	}
	f, err := openShared(path)
	if err != nil {
		return noClaim(contract.NoClaimNoLock, "the lock %s can't be had: %w. %s", path, err, lockCure(path))
	}
	defer f.Close()
	for {
		err = unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB)
		if !errors.Is(err, unix.EINTR) {
			break
		}
	}
	switch {
	case errors.Is(err, unix.EWOULDBLOCK):
		return noClaim(contract.NoClaimHeld, "something has the lock %s, as each controller of it on this machine does, and each reef serve that runs it or is starting it. What to do: run \"sudo fuser -v %[1]s\" to find it. If a reef serve has it, stop that one, or take the unit off it. Else end what has it", path)
	case err != nil:
		return noClaim(contract.NoClaimNoLock, "the lock %s can't be had: %w. %s", path, err, lockCure(path))
	}
	return nil
}

// lockCure is what to do when the lock at path can't be had. Where there is no such file only root can write in the folder. The
// name of the file with the cure matters: of two that have the same path systemd takes the first by name, and its own is
// legacy.conf.
func lockCure(path string) string {
	if _, err := os.Lstat(path); err == nil {
		return fmt.Sprintf("What to do: the file is there, so see whose it is (\"ls -l %[1]s\") and who has it (\"sudo fuser -v %[1]s\"). End what has it alone, or have its owner make it a plain file that all can read. A controller that runs gets the lock a moment later, or at its next start. If this is still said after that, restart reef serve", path)
	}
	return "What to do: if " + lockFolder + " can't be written by the user that runs reef serve, put the line \"d " + lockFolder +
		" 1777 root root -\" into /etc/tmpfiles.d/00-reef.conf and run \"sudo systemd-tmpfiles --create /etc/tmpfiles.d/00-reef.conf\". Then restart reef serve"
}
