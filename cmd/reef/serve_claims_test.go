package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/reef/internal/contract"
	"github.com/joyautomation/reef/internal/follow"
	"github.com/joyautomation/reef/internal/reconcile"
	"github.com/joyautomation/reef/internal/report"
	"github.com/joyautomation/reef/internal/serve"
)

func TestTheLeavesOfAReport(t *testing.T) {
	at := time.Unix(5, 0)
	rel := reconcile.Released{Values: "none", At: at, Clean: true}
	no := func(code string) error { return &serve.NoClaim{Code: code, Err: errors.New("pid 7 of user ann")} }
	for name, c := range map[string]struct {
		err    error
		had    bool
		hadErr error
		noCopy bool
		want   report.Leave
	}{
		"let go":                     {had: true, want: report.Leave{Unit: "well", Claim: &report.Claim{Values: "none", At: at, Clean: true}}},
		"not had here":               {want: report.Leave{Unit: "well", Why: contract.NoClaimNoMemory}},
		"whether it was is unread":   {had: true, hadErr: errors.New("x"), want: report.Leave{Unit: "well", Why: contract.NoClaimNoMemory}},
		"a stranger":                 {had: true, err: no(contract.NoClaimStranger), want: report.Leave{Unit: "well", Why: contract.NoClaimStranger}},
		"it runs":                    {had: true, err: no(contract.NoClaimRuns), want: report.Leave{Unit: "well", Why: contract.NoClaimRuns}},
		"it runs, without a copy":    {had: true, noCopy: true, err: no(contract.NoClaimRuns), want: report.Leave{Unit: "well", Why: contract.NoClaimNoCopy}},
		"without a copy, a stranger": {had: true, noCopy: true, err: no(contract.NoClaimStranger), want: report.Leave{Unit: "well", Why: contract.NoClaimStranger}},
		"another error":              {had: true, err: errors.New("x"), want: report.Leave{Unit: "well", Why: contract.NoClaimCantLook}},
	} {
		var log []string
		cl := &claims{"b", func(string) (reconcile.Released, error) { return rel, c.err }, func(string) (bool, error) { return c.had, c.hadErr },
			func(f string, a ...any) { log = append(log, fmt.Sprintf(f, a...)) }, map[string]string{}}
		l := follow.Leaving{By: "h", Units: []follow.Leave{{Unit: "well", To: "a", NoCopy: c.noCopy}}}
		for range 2 {
			if got := cl.of(l, "h"); !reflect.DeepEqual(got, []report.Leave{c.want}) {
				t.Errorf("%s: %+v", name, got)
			}
		}
		if len(log) != 1 || !strings.Contains(log[0], "well") {
			t.Errorf("%s: logged %q", name, log)
		}
		if c.want.Claim == nil && (!strings.Contains(log[0], "it can't say that it has let go of well") || strings.Contains(log[0], "released")) {
			t.Errorf("%s: the log has it as let go: %s", name, log[0])
		}
		if got := cl.of(l, "other"); got != nil {
			t.Errorf("%s: of another go-ahead: %+v", name, got)
		}
	}
}

// The log has each kind of answer once, also when its words change: those of a controller that is started again and again.
func TestTheLogOfTheLeaves(t *testing.T) {
	var err error
	log, had := []string{}, true
	cl := &claims{"b", func(string) (reconcile.Released, error) { return reconcile.Released{}, err }, func(string) (bool, error) { return had, nil },
		func(f string, a ...any) { log = append(log, fmt.Sprintf(f, a...)) }, map[string]string{}}
	l := follow.Leaving{By: "h", Units: []follow.Leave{{Unit: "well", To: "a"}}}
	for pid := range 5 {
		err = &serve.NoClaim{Code: contract.NoClaimStranger, Err: fmt.Errorf("pid %d", pid)}
		cl.of(l, "h")
	}
	err = nil
	cl.of(l, "h")
	cl.of(l, "h")
	err = &serve.NoClaim{Code: contract.NoClaimStranger, Err: errors.New("pid 9")}
	cl.of(l, "h")
	had = false
	cl.of(l, "h")
	if len(log) != 4 || !strings.HasSuffix(log[0], "pid 0") || !strings.Contains(log[1], "it has let go of well") || !strings.HasSuffix(log[2], "pid 9") ||
		!strings.Contains(log[3], "put well back on b in system.yaml") {
		t.Errorf("%q", log)
	}
	// What to do about a look that hangs is said although the same code came before it.
	had = true
	for _, hangs := range []bool{false, false, true, true} {
		err = &serve.NoClaim{Code: contract.NoClaimCantLook, Err: fmt.Errorf("hangs: %v", hangs), Hangs: hangs}
		if got := cl.of(l, "h"); len(got) != 1 || got[0].Why != contract.NoClaimCantLook {
			t.Errorf("%+v", got)
		}
	}
	if len(log) != 6 || !strings.HasSuffix(log[4], "hangs: false") || !strings.HasSuffix(log[5], "hangs: true") {
		t.Errorf("%q", log)
	}
	err = &serve.NoClaim{Code: contract.NoClaimCantLook, Err: fmt.Errorf("x: %w", contract.ErrCutOff)}
	if got := cl.of(l, "h"); got != nil || len(log) != 6 {
		t.Errorf("serve ends: %+v, %q", got, log)
	}
}

func TestHadHere(t *testing.T) {
	state := t.TempDir()
	if hadHere(state, "well") {
		t.Error("an empty folder had it")
	}
	putFile(t, filepath.Join(state, "units", "well.last"), `{"export":"c1-1"}`)
	if !hadHere(state, "well") || hadHere(state, "lift") {
		t.Error("a builder's own run isn't heeded")
	}
	// Once an instance joined here its own record alone says it.
	putFile(t, filepath.Join(state, "follow", "instance.json"), "{")
	if hadHere(state, "well") {
		t.Error("the run counts although the folder of the one that joined can't be read")
	}
}

func putFile(t *testing.T, path, body string) {
	t.Helper()
	if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o700), os.WriteFile(path, []byte(body), 0o600)); err != nil {
		t.Fatal(err)
	}
}
