package serve

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/joyautomation/reef/internal/contract"
	"github.com/joyautomation/reef/internal/goahead"
	"github.com/joyautomation/reef/internal/unitmoves"
)

// released has u stopped and copied, with a lock folder of the test's own.
func released(t *testing.T) *releaseRig {
	t.Helper()
	g := newReleaseRig(t, `{"a":1}`, `{"a":2}`)
	g.h.SystemLocks = filepath.Join(t.TempDir(), "reef-s-")
	if _, err := g.h.Release(g.ctx, "u"); err != nil {
		t.Fatal(err)
	}
	return g
}

func (g *releaseRig) no(code string, words ...string) {
	g.t.Helper()
	_, err := g.h.Claim("u")
	var no *NoClaim
	if !errors.As(err, &no) || no.Code != code {
		g.t.Fatalf("%v, want %s", err, code)
	}
	says(g.t, err.Error(), words...)
}

func (g *releaseRig) yes() {
	g.t.Helper()
	out, err := g.h.Claim("u")
	if err != nil {
		g.t.Fatal(err)
	}
	g.has(out, `{"a":2}`)
}

func TestAClaim(t *testing.T) {
	g := newReleaseRig(t, `{"a":1}`, `{"a":2}`)
	g.h.SystemLocks = filepath.Join(t.TempDir(), "reef-s-")
	g.no(contract.NoClaimRuns)
	if !g.runs() {
		t.Fatal("the look stopped it")
	}
	if _, err := g.h.Release(g.ctx, "u"); err != nil {
		t.Fatal(err)
	}
	g.yes()
	g.yes()

	// Each copy that isn't of the last run's end is none.
	p := g.h.releasedPath("u")
	good, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(c string) string{
		"first":       func(c string) string { return strings.Replace(c, "{", `{"first":true,`, 1) },
		"damaged":     func(c string) string { return strings.Replace(c, "{", `{"damaged":true,`, 1) },
		"another run": func(c string) string { return strings.Replace(c, `"run":"`, `"run":"x`, 1) },
		"no JSON":     func(c string) string { return c[1:] },
		"no time": func(c string) string {
			var r releasedCopy
			if err := json.Unmarshal([]byte(c), &r); err != nil {
				t.Fatal(err)
			}
			r.At = time.Time{}
			b, _ := json.Marshal(r)
			return string(b)
		},
	} {
		if err := os.WriteFile(p, []byte(change(string(good))), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Log(name)
		g.no(contract.NoClaimNoCopy)
	}
	os.Remove(p)
	g.no(contract.NoClaimNoCopy)
	if err := os.WriteFile(p, good, 0o600); err != nil {
		t.Fatal(err)
	}
	g.yes()
	if err := os.WriteFile(g.h.lastPath("u"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	g.no(contract.NoClaimNoCopy, "record")
}

// A leftover of this state folder has the run lock, whatever it is and wherever it runs.
func TestNoClaimWhileTheRunLockIsHeld(t *testing.T) {
	g := released(t)
	f, err := openLock(g.h.lock("u").Path)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := tryLock(f); !ok || err != nil {
		t.Fatal(ok, err)
	}
	c := process(t, t.TempDir(), "echo up; exec sleep 60", f)
	f.Close()
	g.no(contract.NoClaimHeld, g.h.lock("u").Path)
	end(t, c)
	g.yes()
	if err := os.Remove(g.h.lock("u").Path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(g.h.lock("u").Path, 0o700); err != nil {
		t.Fatal(err)
	}
	g.no(contract.NoClaimHeld, "can't be looked at")
}

// naut is a script with this name that runs with these arguments in dir.
func naut(t *testing.T, name, dir, body string, args ...string) *exec.Cmd {
	t.Helper()
	bin := filepath.Join(t.TempDir(), name)
	ready := filepath.Join(t.TempDir(), "ready")
	if err := os.WriteFile(bin, []byte("#!/usr/bin/python3\nimport time,ctypes\n"+body+"\nopen("+fmt.Sprintf("%q", ready)+",'w')\ntime.sleep(60)\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	c := exec.Command(bin, args...)
	c.Dir, c.Stderr = dir, os.Stderr
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Process.Kill(); c.Wait() })
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(ready); err == nil {
			return c
		}
		if time.Now().After(end) {
			t.Fatal("it never ran")
		}
	}
}

// A controller that somebody else started is found by its folder or its arguments. What only looks like one isn't taken for it.
func TestNoClaimBesideAStranger(t *testing.T) {
	g := released(t)
	run := []string{"run", "-m", "nautilus.yaml"}
	elsewhere, links := t.TempDir(), t.TempDir()
	link := func(dir string) { // the links to units that some of these go by
		for name, to := range map[string]string{"mine": "units/u", "below": "units/u/screens", "other": "units/v"} {
			to = filepath.Join(links, "theirs", to)
			if err := errors.Join(os.MkdirAll(to, 0o755), os.WriteFile(filepath.Join(to, "nautilus.yaml"), nil, 0o600), os.Symlink(to, filepath.Join(dir, name))); err != nil {
				t.Fatal(err)
			}
		}
	}
	link(links)
	for name, c := range map[string]struct {
		bin, dir string
		args     []string
		found    bool
	}{
		"in another state folder":   {"naut", "units/u", run, true},
		"with other arguments":      {"naut-0.24", "units/u", []string{"run"}, true},
		"under another name":        {"controller", "units/u", run, true},
		"from another folder":       {"naut", "x", []string{"run", "-m", elsewhere + "/units/u/nautilus.yaml"}, true},
		"by a path from its parent": {"naut", "units", []string{"run", "-m", "../units/u/nautilus.yaml"}, true},
		"with a path from the repo": {"naut", "repo", []string{"run", "-m", "units/u/nautilus.yaml"}, true},
		"with its folder":           {"naut", "repo", []string{"run", "units/u"}, true},
		"with a path and a dot":     {"naut", "repo", []string{"run", "./units/u"}, true},
		"from the folder units":     {"naut", "repo/units", []string{"run", "u"}, true},
		"from another unit's":       {"naut", "repo/units/v", []string{"run", "../u"}, true},
		"from below it":             {"naut", "units/u/screens", []string{"run", ".."}, true},
		"by a link to it":           {"naut", "repo", []string{"run", "mine"}, true},
		"by a link and a flag":      {"naut", "repo", []string{"run", "-m=mine/nautilus.yaml"}, true},
		"by a link to below it":     {"naut", "repo", []string{"run", "below/.."}, true},
		"by a whole path of a link": {"naut", "x", []string{"run", "-m", links + "/mine/nautilus.yaml"}, true},
		"by a link to another one":  {"naut", "repo", []string{"run", "other"}, false},
		"by a link that leads away": {"naut", "repo", []string{"run", "other/../v"}, false},
		"with a flag and its value": {"naut", "repo", []string{"run", "-m=units/u/nautilus.yaml"}, true},
		"relative to its project":   {"naut", "repo", []string{"run", "-m", "u/nautilus.yaml", "units"}, true},
		"another unit":              {"naut", "units/u2", run, false},
		"another one from the repo": {"naut", "repo", []string{"run", "units/u2"}, false},
		"the folder above":          {"naut", "units/u2", []string{"run", "../u3/../u2"}, false},
		"something else there":      {"editor", "units/u", []string{"nautilus.yaml"}, false},
		"the file manager":          {"nautilus", "units/u", nil, false},
	} {
		t.Run(name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), c.dir)
			if c.dir == "repo" {
				if err := os.MkdirAll(dir, 0o755); err != nil {
					t.Fatal(err)
				}
				link(dir)
			}
			p := naut(t, c.bin, dir, "", c.args...)
			h := &releaseRig{t, g.h, g.r, g.ctx}
			if !c.found {
				h.yes()
				return
			}
			h.no(contract.NoClaimStranger, fmt.Sprintf("pid %d of user ", p.Process.Pid), ", in "+p.Dir, "if it is a controller of this unit, end it", "of another system")
			if gone(p.Process.Pid) {
				t.Error("the look ended it")
			}
			end(t, p)
			h.yes()
		})
	}
	// Its folder is gone, and it runs on.
	dir := filepath.Join(t.TempDir(), "units", "u")
	naut(t, "naut", dir, "", "run")
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	g.no(contract.NoClaimStranger, "(deleted)")
}

// A process whose folder can't be read: here one that has made itself unreadable, which to a user is as one of another user.
func TestNoClaimWhenAControllerCannotBeSeen(t *testing.T) {
	g := released(t)
	const hide = "ctypes.CDLL(None).prctl(4, 0, 0, 0, 0)" // PR_SET_DUMPABLE
	quiet := naut(t, "editor", t.TempDir(), hide, "x")
	if _, err := os.Readlink(fmt.Sprintf("/proc/%d/cwd", quiet.Process.Pid)); err == nil {
		t.Skip("this user can read the folder of every process")
	}
	g.yes()                                                    // it isn't like a controller
	for _, arg := range []string{"units/u", "nautilus.yaml"} { // what it starts from isn't known
		c := naut(t, "naut", t.TempDir(), hide, "run", arg)
		g.no(contract.NoClaimCantLook, fmt.Sprintf("pid %d of user ", c.Process.Pid))
		end(t, c)
	}
	whole := naut(t, "naut", t.TempDir(), hide, "run", "/repo/units/u")
	g.no(contract.NoClaimStranger, fmt.Sprintf("pid %d of user ", whole.Process.Pid), "a folder that this user can't see", `by "/repo/units/u"`)
	end(t, whole)
	c := naut(t, "naut", t.TempDir(), hide, "run", "-m", "nautilus.yaml")
	g.no(contract.NoClaimCantLook, fmt.Sprintf("pid %d of user ", c.Process.Pid))
	end(t, c)
	g.yes()
}

// A controller whose process has another name is known by its first argument, or by its program.
func TestNoClaimBesideAControllerUnderAnotherName(t *testing.T) {
	g := released(t)
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(bash)
	if err != nil {
		t.Fatal(err)
	}
	bin, link := filepath.Join(t.TempDir(), "naut"), filepath.Join(t.TempDir(), "runner")
	if err := errors.Join(os.WriteFile(bin, b, 0o755), os.Symlink(bin, link)); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "units", "u")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	called := exec.Command(bash, "-c", sleeps)
	called.Args[0] = "/opt/naut"
	for _, c := range []*exec.Cmd{called, exec.Command(link, "-c", sleeps)} {
		started(t, c, dir)
		g.no(contract.NoClaimStranger, fmt.Sprint(c.Process.Pid))
		end(t, c)
		g.yes()
	}
}

// A /proc in which a controller could be missed gives no claim.
func TestNoClaimWithoutAWholeLook(t *testing.T) {
	g := released(t)
	old := procAt
	t.Cleanup(func() { procAt = old })
	me := fmt.Sprint(os.Getpid())
	for _, c := range []struct{ option, pid, words string }{
		{",hidepid=2", me, "mounted with hidepid"},
		{"", "1", "doesn't show this process"},
		{"", me, "processes end faster"}, // 7 has no files, as one that ended after the list was made
	} {
		procAt = t.TempDir()
		for p, body := range map[string]string{
			"self/mountinfo": "26 23 0:26 / /proc rw - proc proc rw" + c.option + "\n", "self/uid_map": "0 1000 1\n", "self/status": "CapEff:\t0000000000000000\n",
		} {
			p = filepath.Join(procAt, p)
			if err := errors.Join(os.MkdirAll(filepath.Dir(p), 0o755), os.WriteFile(p, []byte(body), 0o600)); err != nil {
				t.Fatal(err)
			}
		}
		if err := errors.Join(os.Mkdir(filepath.Join(procAt, c.pid), 0o755), os.Mkdir(filepath.Join(procAt, "7"), 0o755)); err != nil {
			t.Fatal(err)
		}
		g.no(contract.NoClaimCantLook, c.words)
	}
	procAt = old
	g.yes()
}

func TestProcHides(t *testing.T) {
	const own = "26 23 0:26 / /proc rw,nosuid shared:13 - proc proc rw"
	for name, c := range map[string]struct {
		mounts     string
		hides, err bool
	}{
		"plain":              {own + "\n", false, false},
		"off":                {own + ",hidepid=0\n", false, false},
		"off by its name":    {own + ",hidepid=off\n", false, false},
		"noaccess":           {own + ",hidepid=noaccess\n", true, false},
		"a number":           {own + ",gid=5,hidepid=2\n", true, false},
		"ptraceable":         {own + ",hidepid=ptraceable\n", true, false},
		"one below another":  {own + ",hidepid=invisible\n" + own + "\n", true, false},
		"somewhere else":     {own + "\n27 23 0:27 / /x/proc rw - proc proc rw,hidepid=2\n", false, false},
		"no proc at all":     {"27 23 0:27 / /x rw - ext4 /dev/x rw\n", false, true},
		"nothing":            {"", false, true},
		"no optional fields": {"26 23 0:26 / /proc rw - proc proc rw,hidepid=2\n", true, false},
	} {
		if hides, err := hidepid(c.mounts); hides != c.hides || (err != nil) != c.err {
			t.Errorf("%s: %v %v", name, hides, err)
		}
	}
	const all, one = "         0          0 4294967295\n", "0 1000 1\n"
	if !tracesAll("000001ffffffffff", all) || tracesAll("000001ffffffffff", one) || tracesAll("0000000000000000", all) || tracesAll("000001fffff7ffff", all) || tracesAll("", all) {
		t.Error("who sees every process is told wrongly")
	}
	if hides, err := procs(procAt).hides(); err != nil || hides {
		t.Errorf("here: %v %v", hides, err)
	}
}

// The state and the number of threads in /proc/<pid>/stat.
func TestAnEndedProcessIsNoController(t *testing.T) {
	stat := func(name, state, threads string) []byte {
		return []byte("7 (" + name + ") " + state + strings.Repeat(" 0", 16) + " " + threads + " 0 99")
	}
	for name, c := range map[string]struct {
		stat  []byte
		name  string
		ended bool
	}{
		"it runs":                     {stat("naut", "S", "9"), "naut", false},
		"ended":                       {stat("naut", "Z", "1"), "naut", true},
		"its first thread ended":      {stat("naut", "Z", "3"), "naut", false},
		"a name with its own bracket": {stat("a) Z 1 (naut", "S", "1"), "a) Z 1 (naut", false},
		"cut off":                     {[]byte("7 (naut) Z"), "naut", false},
		"something else":              {[]byte("?"), "naut?", false},
	} {
		if got, ended := nameOf(c.stat); got != c.name || ended != c.ended {
			t.Errorf("%s: %q %v", name, got, ended)
		}
	}
	c := exec.Command("true")
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	defer c.Wait()
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", c.Process.Pid))
		if err != nil {
			t.Fatal(err)
		}
		if _, ended := nameOf(b); ended {
			break
		}
		if time.Now().After(end) {
			t.Fatalf("it ended, and isn't taken so: %s", b)
		}
	}
}

// The lock that the runs of every state folder share: held, or not to be had.
func TestNoClaimWithoutTheSharedLock(t *testing.T) {
	g := released(t)
	path := g.h.lock("u").Shared
	f, has := shareLock(t.Context(), path)
	if !has {
		t.Fatal("no lock")
	}
	g.no(contract.NoClaimHeld, path, "If a reef serve has it, stop that one")
	f.Close()
	g.yes()
	if !alone(t, path) {
		t.Error("the claim kept the lock")
	}

	prefix := g.h.SystemLocks
	g.h.SystemLocks = ""
	g.no(contract.NoClaimNoLock, "no id")
	// As on a machine where only root can write there.
	shut := filepath.Join(t.TempDir(), "shut")
	if err := os.Mkdir(shut, 0o500); err != nil {
		t.Fatal(err)
	}
	g.h.SystemLocks = filepath.Join(shut, "reef-s-")
	if os.Geteuid() != 0 {
		g.no(contract.NoClaimNoLock, "00-reef.conf", "d /run/lock 1777 root root -")
	}
	g.h.SystemLocks = prefix
	os.Remove(path)
	if err := os.Symlink(filepath.Join(t.TempDir(), "x"), path); err != nil {
		t.Fatal(err)
	}
	g.no(contract.NoClaimNoLock, path, "the file is there", "sudo fuser -v "+path)
}

// A process that doesn't answer keeps the look waiting. That costs the claim, and no start, no second look and no end of serve.
func TestALookThatIsStuck(t *testing.T) {
	g := released(t)
	old, limit := procAt, lookLimit
	t.Cleanup(func() { procAt, lookLimit = old, limit })
	lookLimit = 100 * time.Millisecond
	// A process whose command line is a pipe that nobody writes to.
	me := fmt.Sprint(os.Getpid())
	d := t.TempDir()
	for p, body := range map[string]string{"self/mountinfo": "26 23 0:26 / /proc rw - proc proc rw\n", me + "/stat": "", "7/stat": "7 (sh) S"} {
		p = filepath.Join(d, p)
		if err := errors.Join(os.MkdirAll(filepath.Dir(p), 0o755), os.WriteFile(p, []byte(body), 0o600)); err != nil {
			t.Fatal(err)
		}
	}
	pipe := filepath.Join(d, "7", "cmdline")
	if err := unix.Mkfifo(pipe, 0o600); err != nil {
		t.Fatal(err)
	}
	goOn := func() {
		t.Helper()
		w, err := os.OpenFile(pipe, os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		w.Close()
		waitFor(t, "the look to end", func() bool { return g.h.looking.Load() == nil })
	}
	procAt = d
	g.no(contract.NoClaimCantLook, "pid 7 ")
	time.Sleep(lookLimit) // whatever the first one said, it has been there for long now
	procAt = old
	began := time.Now()
	g.no(contract.NoClaimCantLook, "pid 7 hasn't said for", "ls -l /proc/7/cwd", "end it") // no second look beside it
	lookLimit = time.Minute
	if err := g.h.Start(g.ctx, "u", "c1"); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(began); took > 20*time.Second {
		t.Errorf("a claim and a start waited %s for it", took)
	}
	goOn()
	g.put(retainFile, `{"a":2}`)
	if _, err := g.h.Release(g.ctx, "u"); err != nil {
		t.Fatal(err)
	}
	g.yes()

	procAt = d
	ctx, cancel := context.WithCancel(t.Context())
	g.h.Ctx = ctx
	said := make(chan error)
	go func() { _, err := g.h.Claim("u"); said <- err }()
	waitFor(t, "the look", func() bool { at := g.h.looking.Load(); return at != nil && at.Load() != nil && at.Load().pid == 7 })
	// A start meanwhile would need the lock of the unit's runs.
	f, err := openLock(g.h.lock("u").Path)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := tryLock(f); !ok || err != nil {
		t.Errorf("the look has the run lock: %v %v", ok, err)
	}
	f.Close()
	cancel()
	if err := <-said; !errors.Is(err, contract.ErrCutOff) {
		t.Errorf("serve ends: %v", err)
	}
	goOn()
}

// A look that is only slow is at some process at each moment. Nobody is told to end that one.
func TestALookThatIsSlow(t *testing.T) {
	g := released(t)
	at := new(lookAt)
	g.h.looking.Store(at)
	says := func(hangs bool, has, not string) {
		t.Helper()
		_, err := g.h.Claim("u")
		var no *NoClaim
		if !errors.As(err, &no) || no.Code != contract.NoClaimCantLook || no.Hangs != hangs || !strings.Contains(no.Error(), has) || strings.Contains(no.Error(), not) {
			t.Errorf("%+v, want %q and not %q", no, has, not)
		}
	}
	at.Store(&spot{since: time.Now()})
	says(false, "isn't over. It goes on", "pid")
	at.Store(&spot{since: time.Now().Add(-2 * lookLimit)})
	says(true, "for 6s it has waited for this machine to list them or to say whose they are. What to do: if this is still said in a few minutes, restart reef serve", "pid")
	for pid := range 3 { // it is long under way, and came to this one just now
		at.Store(&spot{pid + 5, time.Now()})
		says(false, fmt.Sprintf("at pid %d now", pid+5), "end it")
	}
	at.Store(&spot{7, time.Now().Add(-2 * lookLimit)})
	says(true, "pid 7 hasn't said for 6s", "goes on")
	says(true, "If pid 7 has ended and this is still said, Reef itself waits for a folder that pid 7 was told: bring that folder back, or restart reef serve", "goes on")
	g.h.looking.Store(nil)
	g.yes()
}

// The look found a controller, and asks the system whose it is: that it waits there has to do with no process.
func TestALookThatAsksForAUser(t *testing.T) {
	g := released(t)
	was, old := lookLimit, procAt
	t.Cleanup(func() { lookLimit, procAt = was, old })
	lookLimit = 100 * time.Millisecond
	d := t.TempDir()
	for p, body := range map[string]string{"self/mountinfo": "26 23 0:26 / /proc rw - proc proc rw\n", fmt.Sprintf("%d/stat", os.Getpid()): "", "7/stat": "7 (naut) S", "7/cmdline": "naut\x00run\x00"} {
		p = filepath.Join(d, p)
		if err := errors.Join(os.MkdirAll(filepath.Dir(p), 0o755), os.WriteFile(p, []byte(body), 0o600)); err != nil {
			t.Fatal(err)
		}
	}
	status := filepath.Join(d, "7", "status") // a pipe that nobody writes to
	if err := errors.Join(os.Symlink("/elsewhere/units/u", filepath.Join(d, "7", "cwd")), unix.Mkfifo(status, 0o600)); err != nil {
		t.Fatal(err)
	}
	procAt = d
	says := func(has string) {
		t.Helper()
		_, err := g.h.Claim("u")
		if err == nil || !strings.Contains(err.Error(), has) || strings.Contains(err.Error(), "pid") {
			t.Errorf("%v, want %q and no pid", err, has)
		}
	}
	says("isn't over")
	lookLimit = time.Minute
	says("It goes on") // it asks only since a moment ago
	lookLimit = 100 * time.Millisecond
	time.Sleep(lookLimit)
	says("restart reef serve")
	w, err := os.OpenFile(status, os.O_RDWR, 0) // it waits for no reader
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprintln(w, "Uid:\t0\t0\t0\t0")
	w.Close()
	waitFor(t, "the look to end", func() bool { return g.h.looking.Load() == nil })

	// And before it is at the first process.
	mounts := filepath.Join(d, "self", "mountinfo")
	if err := errors.Join(os.Remove(mounts), unix.Mkfifo(mounts, 0o600)); err != nil {
		t.Fatal(err)
	}
	says("restart reef serve")
	if w, err = os.OpenFile(mounts, os.O_RDWR, 0); err != nil {
		t.Fatal(err)
	}
	w.Close()
	waitFor(t, "that look to end", func() bool { return g.h.looking.Load() == nil })
}

// A run that couldn't have the lock at its start gets it once it can, and has it until it ends. Before that no unit is claimed.
func TestARunGetsTheSharedLockLater(t *testing.T) {
	was := lockAgain
	lockAgain = 20 * time.Millisecond
	t.Cleanup(func() { lockAgain = was })
	g := released(t)
	path := filepath.Join(filepath.Dir(g.h.SystemLocks), "reef-s-other.lock")
	f, err := openShared(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := unix.Flock(int(f.Fd()), unix.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	l, _ := unitRun(t)
	l.Shared = path
	if err := g.h.Sup.Start(t.Context(), Spec{Name: "other", Lock: &l, Grace: 3 * time.Second, Cmd: func(ctx context.Context, _ int) *exec.Cmd {
		c := exec.CommandContext(ctx, "sleep", "60")
		c.Env = []string{"PATH=/usr/bin:/bin"}
		return c
	}}); err != nil {
		t.Fatal(err)
	}
	wait := func(what string, ok func() bool) {
		t.Helper()
		for end := time.Now().Add(20 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatal(what)
			}
		}
	}
	runs := func() bool {
		return slices.ContainsFunc(g.h.Sup.Statuses(), func(s Status) bool { return s.Name == "other" && s.Running })
	}
	wait("it never started", runs)
	g.no(contract.NoClaimNoLock, "other runs without the lock")
	unix.Flock(int(f.Fd()), unix.LOCK_UN)
	wait("it never got the lock", func() bool { return len(g.h.Sup.Unlocked()) == 0 })
	if alone(t, path) {
		t.Error("the lock went with this process's file")
	}
	if !runs() {
		t.Error("it was started again")
	}
	g.yes()
	g.h.Sup.Stop("other")
	if !alone(t, path) {
		t.Error("it ended, and somebody has the lock")
	}

	// One that never gets it counts only as long as it runs.
	if err := unix.Flock(int(f.Fd()), unix.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	sup := NewSupervisor(nil)
	if err := sup.Start(t.Context(), Spec{Name: "x", Lock: &l, Cmd: func(ctx context.Context, _ int) *exec.Cmd {
		c := exec.CommandContext(ctx, "sleep", "60")
		c.Env = []string{"PATH=/usr/bin:/bin"}
		return c
	}}); err != nil {
		t.Fatal(err)
	}
	wait("it isn't said to be without", func() bool { return slices.Equal(sup.Unlocked(), []string{"x"}) })
	sup.Stop("x")
	if got := sup.Unlocked(); len(got) != 0 {
		t.Errorf("%q", got)
	}
}

// A start that began before the claim was ready makes it none, whether it is still under way or over.
func TestAStartAndAClaimDoNotCross(t *testing.T) {
	g := released(t)
	no := errors.New("it runs elsewhere")
	in, out := make(chan struct{}), make(chan struct{})
	g.h.MayStart = func(context.Context, string, string) error { close(in); <-out; return no }
	done := make(chan error)
	go func() { done <- g.h.Start(g.ctx, "u", "c1") }()
	<-in
	g.no(contract.NoClaimRuns)
	close(out)
	if err := <-done; !errors.Is(err, no) {
		t.Fatal(err)
	}
	g.yes()

	g.h.MayStart = func(context.Context, string, string) error { return no }
	at(t, "looked", func() { g.h.Start(g.ctx, "u", "c1") })
	g.no(contract.NoClaimRuns, "meanwhile")
	testHookStep = func(string) {}
	g.yes()

	// Many at once, for the race detector: a claim that holds never comes while it runs.
	g.h.MayStart = nil
	var all sync.WaitGroup
	all.Go(func() {
		for range 3 {
			if err := g.h.Start(g.ctx, "u", "c1"); err != nil {
				t.Error(err)
			}
			if _, err := g.h.Claim("u"); err == nil {
				t.Error("it runs, and is claimed")
			}
			g.h.Stop("u")
		}
	})
	all.Go(func() {
		for range 30 {
			g.h.Claim("u")
		}
	})
	all.Wait()
	g.no(contract.NoClaimNoCopy) // it ran since
}

// A claim is sent a moment after the look. What keeps a start of that moment down is the order itself, which every start asks for
// once it is counted: one that asked before the order was held is under way, or runs, for each look after it.
func TestNoStartAfterAClaim(t *testing.T) {
	g := released(t)
	order := goahead.Record{Number: 7, Instances: []goahead.Instance{{Name: "a", Commit: "c1"}, {Name: "b", Commit: "c1"}},
		Moves: []goahead.Move{{Unit: "u", From: "a", To: "b", State: goahead.Ordered}}}
	var held atomic.Pointer[goahead.Record]
	held.Store(&goahead.Record{Number: 6, Instances: order.Instances})
	broken := errors.New("git is broken")
	asked, goOn := make(chan struct{}), make(chan struct{})
	onA := func(context.Context, string) (goahead.Places, error) { return goahead.Places{"u": {"a": true}}, nil }
	guard := unitmoves.Check{State: g.h.StateDir, Instance: "a", At: onA, Homes: onA,
		Held: func(context.Context) (unitmoves.Held, error) { return unitmoves.Held{Record: *held.Load()}, nil }}
	g.h.MayStart = func(ctx context.Context, unit, commit string) error {
		err := guard.MayStart(ctx, unit, commit)
		close(asked)
		<-goOn
		return err
	}
	done := make(chan error)
	go func() { done <- g.h.Start(g.ctx, "u", "c1") }()
	<-asked // by the go-ahead before the order
	if err := unitmoves.MarkFor(g.h.StateDir, unitmoves.Box{Name: "a"}, order); err != nil {
		t.Fatal(err)
	}
	held.Store(&order)
	g.no(contract.NoClaimRuns)
	close(goOn)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	g.no(contract.NoClaimRuns)

	g.put(retainFile, `{"a":2}`)
	if _, err := g.h.Release(g.ctx, "u"); err != nil {
		t.Fatal(err)
	}
	g.yes()
	guard.At = func(context.Context, string) (goahead.Places, error) { return nil, broken } // the worst for a start to go by
	g.h.MayStart = guard.MayStart
	for range 2 {
		if err := g.h.Start(g.ctx, "u", "c1"); err == nil || !strings.Contains(err.Error(), "it went from here to b") {
			t.Fatalf("%v", err)
		}
		if g.h.Running()["u"] != "" {
			t.Fatal("it runs after the claim")
		}
		g.yes()
	}
}

// Another serve on this machine, with a state folder of its own, has the unit: no claim at any moment, also while there is no
// process of it to see.
func TestNoClaimBesideAnotherServe(t *testing.T) {
	other := func(t *testing.T, g *releaseRig, naut string) *NautHost {
		t.Helper()
		b, _ := fakeHost(t)
		b.SystemLocks = g.h.SystemLocks
		if naut != "" {
			if err := os.WriteFile(b.Naut, []byte(naut), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		return b
	}
	none := func(t *testing.T, g *releaseRig) {
		t.Helper()
		if _, err := g.h.Claim("u"); err == nil {
			t.Fatal("claimed, and the other serve has it")
		}
	}

	t.Run("its controller ends again and again", func(t *testing.T) {
		g := released(t)
		b := other(t, g, "#!/bin/sh\nexit 1\n")
		if err := b.Start(t.Context(), "u", "c1"); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "two runs", func() bool { s := b.Sup.Statuses(); return len(s) == 1 && s[0].Restarts >= 2 })
		for end := time.Now().Add(1500 * time.Millisecond); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
			none(t, g)
		}
		b.Stop("u")
		g.yes()
	})
	t.Run("in the middle of a start", func(t *testing.T) {
		g := released(t)
		b := other(t, g, "")
		n := 0
		look := func() { n++; none(t, g) }
		clear, export := b.MayStart, b.Export
		b.MayStart = func(context.Context, string, string) error { look(); return nil } // clear is over
		b.Export = func(ctx context.Context, commit, dst string) error { look(); return export(ctx, commit, dst) }
		at(t, "copied", look)
		if err := b.Start(t.Context(), "u", "c1"); err != nil || n != 3 {
			t.Fatal(n, err)
		}
		b.MayStart = clear
		none(t, g)
		b.Stop("u")
		g.yes()
	})
	t.Run("a start that fails", func(t *testing.T) {
		g := released(t)
		b := other(t, g, "")
		no := errors.New("no")
		b.MayStart = func(context.Context, string, string) error { none(t, g); return no }
		if err := b.Start(t.Context(), "u", "c1"); !errors.Is(err, no) {
			t.Fatal(err)
		}
		g.yes()
		b.MayStart = nil
		b.Sup = NewSupervisor(nil) // it starts nothing
		if err := b.Start(t.Context(), "u", "c1"); err == nil {
			t.Fatal("it started")
		}
		g.yes()
	})
	t.Run("somebody has the lock alone at the start", func(t *testing.T) {
		was := lockAgain
		lockAgain = 20 * time.Millisecond
		t.Cleanup(func() { lockAgain = was })
		g := released(t)
		b := other(t, g, "#!/bin/sh\nexit 1\n") // so it isn't its controller that has the lock later
		f, err := openShared(b.lock("u").Shared)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if err := unix.Flock(int(f.Fd()), unix.LOCK_EX); err != nil {
			t.Fatal(err)
		}
		if err := b.Start(t.Context(), "u", "c1"); err != nil {
			t.Fatal(err)
		}
		if got := b.unlocked(); !slices.Equal(got, []string{"unit:u"}) {
			t.Errorf("%q", got)
		}
		// Also while no controller of it is there to be without the lock.
		for end, seen := time.Now().Add(20*time.Second), false; !seen; time.Sleep(time.Millisecond) {
			before := b.Sup.Unlocked()
			err := b.nobodyHas(b.lock("other").Shared)
			if seen = len(before) == 0 && len(b.Sup.Unlocked()) == 0; !seen && time.Now().After(end) {
				t.Fatal("its controller never ends")
			}
			var no *NoClaim
			if !errors.As(err, &no) || no.Code != contract.NoClaimNoLock {
				t.Fatalf("the serve is without the lock: %v", err)
			}
		}
		unix.Flock(int(f.Fd()), unix.LOCK_UN)
		waitFor(t, "the serve to have it", func() bool { return b.shared["u"].has.Load() })
		for range 20 {
			none(t, g)
			time.Sleep(10 * time.Millisecond)
		}
		b.Stop("u")
		g.yes()
	})
}

// A lock whose file can't be opened when the unit starts keeps the start from nothing, and the serve has it once it can be.
func TestTheServeGetsALockThatCouldNotBeOpened(t *testing.T) {
	was := lockAgain
	lockAgain = 20 * time.Millisecond
	t.Cleanup(func() { lockAgain = was })
	for name, c := range map[string]struct{ put, cure func(path string) error }{
		"no folder":    {func(p string) error { return os.Remove(filepath.Dir(p)) }, func(p string) error { return os.Mkdir(filepath.Dir(p), 0o755) }},
		"a folder":     {func(p string) error { return os.Mkdir(p, 0o755) }, os.Remove},
		"a link":       {func(p string) error { return os.Symlink("/nowhere", p) }, os.Remove},
		"a named pipe": {func(p string) error { return unix.Mkfifo(p, 0o644) }, os.Remove},
	} {
		t.Run(name, func(t *testing.T) {
			h, ctx := fakeHost(t)
			dir := filepath.Join(t.TempDir(), "lock")
			if err := os.Mkdir(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			h.SystemLocks = filepath.Join(dir, "reef-s-")
			path := h.lock("u").Shared
			if err := c.put(path); err != nil {
				t.Fatal(err)
			}
			if err := h.Start(ctx, "u", "c1"); err != nil {
				t.Fatal(err)
			}
			hold := h.shared["u"]
			time.Sleep(5 * lockAgain)
			if hold.has.Load() {
				t.Fatal("it has a lock that can't be had")
			}
			if err := c.cure(path); err != nil {
				t.Fatal(err)
			}
			waitFor(t, "the serve to have it", hold.has.Load)
			if alone(t, path) {
				t.Error("the lock can be had alone")
			}
			// The controller got no file to hold, and only its next start gives it one. What is to be done says so.
			waitFor(t, "the controller to run", func() bool { return h.Port("u") != 0 })
			if err := h.nobodyHas(h.lock("other").Shared); err == nil || !strings.Contains(err.Error(), "restart reef serve") {
				t.Errorf("%v", err)
			}
			h.Stop("u")
			if !alone(t, path) {
				t.Error("it is stopped, and somebody has the lock")
			}
		})
	}
}

// A second start of a unit that gets past each look for a first one leaves no lock behind.
func TestAHoldThatIsReplacedIsDropped(t *testing.T) {
	h, ctx := fakeHost(t)
	h.SystemLocks = filepath.Join(t.TempDir(), "reef-s-")
	path := h.lock("u").Shared
	h.mu.Lock()
	h.init()
	h.shared["u"] = holdShared(ctx, path)
	h.mu.Unlock()
	if err := h.Start(ctx, "u", "c1"); err != nil {
		t.Fatal(err)
	}
	if h.Stop("u"); !alone(t, path) {
		t.Error("the first hold is open still")
	}
}

func TestRan(t *testing.T) {
	g := newReleaseRig(t, `{"a":1}`, "")
	for range 2 { // while it runs, and after
		if !Ran(g.h.StateDir, "u") || Ran(g.h.StateDir, "other") {
			t.Error("the record of its run isn't heeded")
		}
		g.h.Stop("u")
	}
	if err := os.WriteFile(g.h.lastPath("u"), []byte("{"), 0o600); err != nil || Ran(g.h.StateDir, "u") {
		t.Errorf("a record that can't be read says that it ran: %v", err)
	}
}
