package serve

// The look over every process of this machine for a controller of one unit. Anybody can have started it: a serve with another
// state folder, a person, an older Reef. None is ever signalled.
//
// What is not seen must never pass for what isn't there. By proc(5) each user can read the command line, the name and the state
// of a process, unless /proc is mounted with hidepid. Its folder and its program only its own user can read, and root.
//
// Known: a controller in a container isn't seen where this serve runs in another one. Nor is a naut whose name and command line
// say something else, and whose file does too or is run by another user. Nor is a unit whose folder has another name. A link to
// its folder is followed, where this user can.

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/joyautomation/reef/internal/contract"
)

// procAt is where the processes of this machine are. A test has a folder of its own.
var procAt = "/proc"

// looks is how often we look again when a process ended before it could be told what it was.
const looks = 10

// procs is a folder like /proc: read from procAt once for each look, which can outlast a test.
type procs string

func (d procs) path(pid int, file string) string {
	return filepath.Join(string(d), strconv.Itoa(pid), file)
}

// seen is a process that runs the unit, or can.
type seen struct {
	pid  int
	what string
}

// lookFor is nil when no controller of unit runs on this machine. The error is a *NoClaim. at is where it is.
func (d procs) lookFor(unit string, at *lookAt) error {
	if hidden, err := d.hides(); err != nil {
		return cantLook("whether this machine shows the processes of other users can't be told: %w", err)
	} else if hidden {
		return cantLook("this machine hides the processes of other users (/proc is mounted with hidepid), so a controller of %s could run unseen. What to do: mount /proc without hidepid for reef serve", unit)
	}
	for range looks {
		pids, err := d.pids()
		if err != nil {
			return cantLook("the processes of this machine can't be listed: %w", err)
		}
		var found []seen
		var unseen []int
		again := false
		for _, pid := range pids {
			at.Store(&spot{pid, time.Now()})
			switch k, what := d.kindOf(pid, unit); k {
			case runsUnit:
				found = append(found, seen{pid, what})
			case notSeen:
				unseen = append(unseen, pid)
			case hasEnded: // what it started can have a number that was passed already
				again = true
			}
		}
		at.Store(&spot{since: time.Now()}) // what follows asks for users, and has to do with no one process
		if len(found) > 0 {
			var l, nums strings.Builder
			for i, s := range found {
				if i == maxListed {
					fmt.Fprintf(&l, "\n  and %d more", len(found)-i)
					break
				}
				fmt.Fprintf(&l, "\n  pid %d of %s, %s", s.pid, d.userOf(s.pid), s.what)
				fmt.Fprintf(&nums, " %d", s.pid)
			}
			return noClaim(contract.NoClaimStranger, "a naut that this reef didn't start runs in a folder of a unit %[1]s, or was told to run one. Reef doesn't stop it.%[2]s\n"+
				"What to do: if it is a controller of this unit, end it: when another reef serve has it, stop that one, else run \"kill%[3]s\". "+
				"It can also be the one of a twin or of a check, or of a unit %[1]s of another system: %[1]s can't be let go of while that runs.", unit, l.String(), nums.String())
		}
		if len(unseen) > 0 {
			return cantLook("a controller runs whose folder this user can't see, so nor of which unit it is: %s. What to do: if it is one of %s, end it. Else it has to run as the user of reef serve, or end for as long as this takes",
				d.named(unseen), unit)
		}
		if !again {
			return nil
		}
		time.Sleep(lookGap)
	}
	return cantLook("processes end faster here than they can be looked at. It is tried again")
}

func cantLook(format string, a ...any) error { return noClaim(contract.NoClaimCantLook, format, a...) }

type kind int

const (
	isOther kind = iota
	runsUnit
	notSeen
	hasEnded
)

// kindOf says what pid is to unit, and for runsUnit what there is to see. What looks like a controller and can't be seen is
// notSeen.
func (d procs) kindOf(pid int, unit string) (kind, string) {
	if pid == os.Getpid() {
		return isOther, ""
	}
	stat, err := os.ReadFile(d.path(pid, "stat"))
	if err != nil {
		return unread(err), ""
	}
	name, ended := nameOf(stat)
	if ended {
		return isOther, ""
	}
	line, err := os.ReadFile(d.path(pid, "cmdline"))
	if err != nil {
		return unread(err), ""
	}
	args := strings.Split(strings.TrimSuffix(string(line), "\x00"), "\x00")
	exe, _ := os.Readlink(d.path(pid, "exe")) // for one of our own user
	if !isNaut(name) && !isNaut(args[0]) && !isNaut(exe) && !strings.HasSuffix(string(line), "\x00"+strings.Join(runArgs, "\x00")+"\x00") {
		return isOther, ""
	}
	cwd, err := os.Readlink(d.path(pid, "cwd"))
	in := cwd
	if cwd = strings.TrimSuffix(cwd, " (deleted)"); inUnit(cwd, unit) {
		return runsUnit, "in " + in
	}
	if err != nil {
		in = "a folder that this user can't see"
	}
	if a, ok := namesUnit(args, cwd, unit); ok {
		return runsUnit, fmt.Sprintf("in %s, by %q", in, a)
	}
	if err != nil {
		return unread(err), ""
	}
	return isOther, ""
}

// inUnit reports whether path is the folder of a unit with this name, or below it.
func inUnit(path, unit string) bool { return strings.Contains(path+"/", "/units/"+unit+"/") }

// namesUnit gives the argument that leads into a folder of unit, for a process that runs in cwd, "" when that isn't known. naut
// takes the folder of the project as an argument, and a manifest relative to that one.
func namesUnit(args []string, cwd, unit string) (string, bool) {
	from := func(dir, a string) string { // "" when that can't be told
		if _, v, ok := strings.Cut(a, "="); ok && strings.HasPrefix(a, "-") {
			a = v
		}
		if a == "" || filepath.IsAbs(a) {
			return a
		}
		if dir == "" {
			return ""
		}
		return dir + "/" + a // not cleaned: that takes ".." off by the text
	}
	for _, a := range args {
		if p := from(cwd, a); p != "" && inUnit(filepath.Clean(p), unit) {
			return a, true
		}
	}
	for _, a := range args[:min(len(args), maxArgs)] { // the kernel takes ".." after a link from where that leads
		if p := from(cwd, a); p != "" {
			if p, err := filepath.EvalSymlinks(p); err == nil && inUnit(p, unit) {
				return a, true
			}
		}
	}
	if cwd == "" {
		return "", false
	}
	for _, project := range args[:min(len(args), maxArgs)] {
		for _, a := range args {
			if p := from(from(cwd, project), a); p != "" && inUnit(filepath.Clean(p), unit) {
				return a, true
			}
		}
	}
	return "", false
}

// maxArgs is more arguments than a controller has: each of these can be the folder that the others start from.
const maxArgs = 32

func unread(err error) kind {
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, unix.ESRCH) {
		return hasEnded
	}
	return notSeen
}

// isNaut goes by the name of a file, with or without its folder: also naut-0.24, but not nautilus, GNOME's file manager.
func isNaut(path string) bool {
	return strings.Contains(strings.ReplaceAll(filepath.Base(path), "nautilus", ""), "naut")
}

// nameOf reads /proc/<pid>/stat. ended: it has, and only its parent hasn't asked yet. One whose first thread alone has ended
// still runs.
func nameOf(stat []byte) (name string, ended bool) {
	open, end := bytes.IndexByte(stat, '('), bytes.LastIndexByte(stat, ')')
	if open < 0 || end < open {
		return "naut?", false // not a form that we know: look closer
	}
	name = string(stat[open+1 : end])
	f := strings.Fields(string(stat[end+1:])) // from field 3, the state; field 20 is the number of threads
	if len(f) < 18 {
		return name, false
	}
	threads, err := strconv.Atoi(f[17])
	return name, (f[0] == "Z" || f[0] == "X") && err == nil && threads <= 1
}

func (d procs) pids() ([]int, error) {
	ents, err := os.ReadDir(string(d))
	if err != nil {
		return nil, err
	}
	var out []int
	for _, e := range ents {
		if pid, err := strconv.Atoi(e.Name()); err == nil {
			out = append(out, pid)
		}
	}
	if !slices.Contains(out, os.Getpid()) {
		return nil, errors.New("/proc doesn't show this process, so it is that of other ones")
	}
	return out, nil
}

// named lists pids with the user of each.
func (d procs) named(pids []int) string {
	var out []string
	for _, pid := range pids[:min(len(pids), maxListed)] {
		out = append(out, fmt.Sprintf("pid %d of %s", pid, d.userOf(pid)))
	}
	if n := len(pids) - len(out); n > 0 {
		out = append(out, fmt.Sprintf("and %d more", n))
	}
	return strings.Join(out, ", ")
}

func (d procs) userOf(pid int) string {
	id, ok := d.statusOf(strconv.Itoa(pid), "Uid:")
	if !ok {
		return "an unknown user"
	}
	if u, err := user.LookupId(id); err == nil {
		return "user " + u.Username
	}
	return "user " + id
}

// statusOf is the first word after key in /proc/<pid>/status.
func (d procs) statusOf(pid, key string) (string, bool) {
	b, err := os.ReadFile(filepath.Join(string(d), pid, "status"))
	if err != nil {
		return "", false
	}
	for l := range strings.Lines(string(b)) {
		if v, ok := strings.CutPrefix(l, key); ok {
			if f := strings.Fields(v); len(f) > 0 {
				return f[0], true
			}
		}
	}
	return "", false
}

// hides reports whether processes of other users are left out of /proc for this one.
func (d procs) hides() (bool, error) {
	mounts, err := os.ReadFile(filepath.Join(string(d), "self", "mountinfo"))
	if err != nil {
		return false, err
	}
	hides, err := hidepid(string(mounts))
	if err != nil || !hides {
		return false, err
	}
	// It hides nothing from who may trace every process: root, and not one of a user namespace.
	ids, err := os.ReadFile(filepath.Join(string(d), "self", "uid_map"))
	if err != nil {
		return false, err
	}
	caps, _ := d.statusOf("self", "CapEff:")
	return !tracesAll(caps, string(ids)), nil
}

func tracesAll(caps, ids string) bool {
	c, err := strconv.ParseUint(caps, 16, 64)
	return err == nil && c&(1<<unix.CAP_SYS_PTRACE) != 0 && slices.Equal(strings.Fields(ids), []string{"0", "0", "4294967295"})
}

// hidepid reports whether a mount at /proc, by the form of proc_pid_mountinfo(5), has that option. Of several on each other any
// one counts.
func hidepid(mounts string) (bool, error) {
	found, hides := false, false
	for l := range strings.Lines(mounts) {
		own, super, ok := strings.Cut(l, " - ")
		o, s := strings.Fields(own), strings.Fields(super)
		if !ok || len(o) < 6 || len(s) < 3 || o[4] != "/proc" || s[0] != "proc" {
			continue
		}
		found = true
		for _, x := range strings.Split(s[2], ",") {
			v, is := strings.CutPrefix(x, "hidepid=")
			hides = hides || is && v != "0" && v != "off"
		}
	}
	if !found {
		return false, errors.New("nothing says how /proc is mounted")
	}
	return hides, nil
}
