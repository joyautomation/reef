package boxserve

import (
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/reef/internal/gitws"
	"github.com/joyautomation/reef/internal/olddata"
	"github.com/joyautomation/reef/internal/pin"
	"github.com/joyautomation/reef/internal/remote"
)

// Reef's git asks Reef itself for the token: here that is the test's own program.
func TestMain(m *testing.M) {
	if len(os.Args) == 3 && os.Args[1] == "git-askpass" {
		if err := remote.Askpass(os.Args[2], os.Getenv, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

var anID = strings.Repeat("ab", 20)

func TestReadAsk(t *testing.T) {
	w, done := pkt("want "+anID+"\n"), pkt("done\n")
	other := pkt("want " + strings.Repeat("cd", 20) + "\n")
	for in, n := range map[string]int{
		"0000":              0,
		w + "0000" + done:   1,
		w + "0000":          1,
		w + "0000" + "0000": 1,
		pkt("want "+anID+" multi_ack_detailed no-done side-band-64k thin-pack no-progress ofs-delta deepen-since deepen-not agent=git/2.43.0-Linux\n") + other + "0000" + done: 2,
		pkt("want "+anID+" object-format=sha1 session-id=x") + "0000" + done:                                                                                                   1,
		w + pkt("deepen 1") + "0000" + pkt("have "+anID+"\n") + "0000" + pkt("have "+anID+"\n") + done:                                                                         1,
		pkt("want "+strings.Repeat("ab", 32)+"\n") + "0000" + done:                                                                                                             1,
		strings.Repeat(w, maxWants) + "0000" + done:                                                                                                                            maxWants,
	} {
		if got, err := readAsk([]byte(in)); err != nil || len(got) != n {
			t.Errorf("%.200q: %d wants, %v", in, len(got), err)
		}
	}
	for what, in := range map[string]string{
		"nothing":                   "",
		"no want":                   "0000" + done,
		"no end of the wants":       w,
		"include-tag":               pkt("want "+anID+" ofs-delta include-tag\n") + "0000" + done,
		"with a value":              pkt("want "+anID+" include-tag=1\n") + "0000" + done,
		"after a tab":               pkt("want "+anID+" ofs-delta\tinclude-tag\n") + "0000" + done,
		"without a blank":           pkt("want "+anID+"include-tag\n") + "0000" + done,
		"on a later want":           w + pkt("want "+anID+" include-tag\n") + "0000" + done,
		"a word on a later want":    w + pkt("want "+anID+" ofs-delta\n") + "0000" + done,
		"filter":                    pkt("want "+anID+" filter\n") + "0000" + done,
		"a word with no value":      pkt("want "+anID+" agent\n") + "0000" + done,
		"deepen-not":                w + pkt("deepen-not private\n") + "0000" + done,
		"deepen-not before":         pkt("deepen-not private\n") + w + "0000" + done,
		"deepen-since":              w + pkt("deepen-since 1\n") + "0000" + done,
		"a filter":                  w + pkt("filter blob:none\n") + "0000" + done,
		"a history cut short":       w + pkt("shallow "+anID+"\n") + "0000" + done,
		"all of one":                w + pkt("shallow "+anID+"\n") + pkt("deepen 1\n") + "0000" + done,
		"a depth of all":            w + pkt("deepen 2147483647\n") + "0000" + done,
		"deepen-relative":           pkt("want "+anID+" deepen-relative\n") + pkt("deepen 1\n") + "0000" + done,
		"no depth":                  w + pkt("deepen 0\n") + "0000" + done,
		"another depth":             w + pkt("deepen 1x\n") + "0000" + done,
		"an unknown line":           w + pkt("x\n") + "0000" + done,
		"a have too early":          w + pkt("have "+anID+"\n") + "0000" + done,
		"a want too late":           w + "0000" + w + done,
		"a deepen-not too late":     w + "0000" + pkt("deepen-not private\n") + done,
		"a name as an id":           pkt("want refs/heads/private\n") + "0000" + done,
		"a short id":                pkt("want "+anID[:12]+"\n") + "0000" + done,
		"capitals":                  pkt("want "+strings.ToUpper(anID)+"\n") + "0000" + done,
		"an id and more":            pkt("want "+anID+"^{tree}\n") + "0000" + done,
		"a zero byte":               pkt("want "+anID+"\x00include-tag\n") + "0000" + done,
		"two lines in one":          pkt("want "+anID+"\ndeepen-not private\n") + "0000" + done,
		"more after done":           w + "0000" + done + w,
		"the newer protocol's":      pkt("command=fetch") + "0001" + w + done + "0000",
		"its mark":                  w + "0001" + "0000" + done,
		"an empty line":             w + "0004" + "0000" + done,
		"an empty line with an end": w + pkt("\n") + "0000" + done,
		"a length in capitals":      "003A" + w[4:] + "0000",
		"a length with a sign":      "+032" + w[4:] + "0000",
		"a length that is no such":  "0003" + "0000",
		"cut off":                   w[:20],
		"a length cut off":          w + "00",
		"too long a line":           fmt.Sprintf("%04x", 65521) + strings.Repeat("x", 65517) + "0000",
		"too many wants":            strings.Repeat(w, maxWants+1) + "0000" + done,
		"too many lines":            w + strings.Repeat("0000", maxLines) + done,
	} {
		if got, err := readAsk([]byte(in)); err == nil || strings.Contains(err.Error(), "private") {
			t.Errorf("%s: %v %v", what, got, err)
		}
	}
}

// What isn't shown stays here also when a caller knows its id, or asks git to add it.
func TestHiddenThingsByTheirID(t *testing.T) {
	b := newBox(t, nil)
	src, copy := filepath.Join(b.dir, "src"), filepath.Join(b.dir, "copy.git")
	commit := func(words string) {
		t.Helper()
		os.Mkdir(filepath.Join(src, "f"), 0o755)
		if err := os.WriteFile(filepath.Join(src, "f", "x"), []byte(words), 0o644); err != nil {
			t.Fatal(err)
		}
		git(t, src, "add", "-A")
		git(t, src, "commit", "-q", "-m", "x")
	}
	commit("a design that nobody approved\n")
	git(t, src, "tag", "-a", "-m", "words of a tag", "v1", "main~1")
	git(t, src, "tag", "-a", "-m", "words of another", "v2", "private")
	git(t, src, "push", "-q", "-f", copy, "private", "v1", "v2")
	id := func(name string) string { t.Helper(); return git(t, copy, "rev-parse", name) }

	auth := basic(gitUser, b.b1)
	ask := func(in string, packed bool) (int, string) {
		t.Helper()
		head := []string{"Content-Type", askType}
		if packed {
			var z bytes.Buffer
			w := gzip.NewWriter(&z)
			w.Write([]byte(in))
			w.Close()
			in, head = z.String(), append(head, "Content-Encoding", "gzip")
		}
		st, _, text := b.call("POST", fetchPath, auth, strings.NewReader(in), head...)
		return st, text
	}
	const words = " side-band-64k ofs-delta"
	unknown := strings.Repeat("12", 20)
	for _, packed := range []bool{false, true} {
		_, no := ask(pkt("want "+unknown+words+"\n")+"0000"+pkt("done\n"), packed)
		if !strings.Contains(no, "not our ref "+unknown) {
			t.Fatalf("an id that isn't there: %q", no)
		}
		for what, x := range map[string]string{"a file": id("private:f/x"), "a folder": id("private:f"), "the top folder": id("private^{tree}"), "a tag on a shown commit": id("v1"),
			"a tag on a hidden one": id("v2"), "a commit": id("private"), "the one before": id("private~1"), "a shown commit's folder": id("main^{tree}")} {
			for how, in := range map[string]string{
				"alone":        pkt("want "+x+words+"\n") + "0000" + pkt("done\n"),
				"beside main":  pkt("want "+b.main+words+"\n") + pkt("want "+x+"\n") + "0000" + pkt("done\n"),
				"with a depth": pkt("want "+x+words+"\n") + pkt("deepen 1\n") + "0000" + pkt("done\n"),
			} {
				st, text := ask(in, packed)
				if st != 200 || strings.ReplaceAll(text, x, unknown) != no {
					t.Errorf("%s, %s: %d %q, and for an unknown id %q", what, how, st, text, no)
				}
			}
		}
		for what, in := range map[string]string{
			"include-tag":                pkt("want "+b.main+words+" include-tag\n") + "0000" + pkt("done\n"),
			"deepen-not, a name":         pkt("want "+b.main+words+"\n") + pkt("deepen-not refs/reef/go\n") + "0000" + pkt("done\n"),
			"deepen-not, hidden":         pkt("want "+b.main+words+"\n") + pkt("deepen-not v1\n") + "0000" + pkt("done\n"),
			"deepen-not, no such":        pkt("want "+b.main+words+"\n") + pkt("deepen-not none\n") + "0000" + pkt("done\n"),
			"all below a hidden commit":  pkt("want "+b.main+words+"\n") + pkt("shallow "+id("private")+"\n") + pkt("deepen 2147483647\n") + "0000" + pkt("done\n"),
			"a hidden commit as the cut": pkt("want "+b.main+words+"\n") + pkt("shallow "+id("private")+"\n") + "0000" + pkt("done\n"),
			"deepen-since":               pkt("want "+b.main+words+"\n") + pkt("deepen-since 1\n") + "0000" + pkt("done\n"),
		} {
			if st, text := ask(in, packed); st != 400 || text != "not what Reef's fetches send\n" {
				t.Errorf("%s: %d %q", what, st, text)
			}
		}
		// The form of the calls above is right, and a commit below a shown one is handed out: main can move between list and fetch.
		for _, x := range []string{b.main, id("main~2")} {
			if st, text := ask(pkt("want "+x+words+"\n")+"0000"+pkt("done\n"), packed); st != 200 || !strings.Contains(text, "PACK") {
				t.Errorf("a shown commit: %d %q", st, text)
			}
		}
	}
	l := b.said()
	if strings.Count(l, "\n") != 2 || !strings.Contains(l, "box-1 asked for something that isn't there") || !strings.Contains(l, "a fetch of box-1 was refused: ") || strings.Contains(l, "read all of") {
		t.Errorf("the log: %q", l)
	}
	// What one box causes keeps nothing of another's out of the log.
	b.call("POST", "/git/box-2/git-upload-pack", basic(gitUser, b.b2), strings.NewReader(pkt("want "+unknown+"\n")+"0000"+pkt("done\n")), "Content-Type", askType)
	if l := b.said(); !strings.Contains(l, "box-2 asked for") || strings.Contains(l, unknown) {
		t.Errorf("the log: %q", l)
	}
}

// Reef's own calls for git, as an instance makes them: what the tip is, a look at the go-ahead alone, all of it, and the next one.
func TestReefsOwnFetches(t *testing.T) {
	b := newBox(t, nil)
	p, err := pin.Parse(b.s.Pin)
	if err != nil {
		t.Fatal(err)
	}
	git(t, b.s.Repo, "update-ref", "-d", olddata.Refs+"go") // a follower doesn't take over a repo with one
	dir, token := filepath.Join(b.dir, "follower.git"), b.write("token", b.b1, 0o600)
	if err := gitws.Init(context.Background(), dir); err != nil {
		t.Fatal(err)
	}
	if _, err := gitws.OpenFollowing(context.Background(), dir, t.TempDir(), nil); err != nil { // makes the place for what is fetched
		t.Fatal(err)
	}
	r, err := remote.NewPinnedReader(b.url+"/git/box-1", p, token, dir, filepath.Join(b.dir, "scratch"))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	for i := range 3 {
		tip, err := r.Tip(ctx)
		if want := git(t, b.s.Repo, "rev-parse", "refs/reef/go"); err != nil || tip != want {
			t.Fatalf("%d, the tip: %s %v", i, tip, err)
		}
		if commit, _, _, err := r.Look(ctx); commit != tip {
			t.Errorf("%d, a look: %s %v", i, commit, err)
		}
		if err := r.Fetch(ctx); err != nil {
			t.Errorf("%d, all of it: %v", i, err)
		}
		if got := git(t, dir, "rev-parse", gitws.Incoming); got != tip {
			t.Errorf("%d: %s came", i, got)
		}
		git(t, filepath.Join(b.dir, "src"), "checkout", "-q", "main")
		git(t, filepath.Join(b.dir, "src"), "commit", "-q", "--allow-empty", "-m", "more")
		git(t, filepath.Join(b.dir, "src"), "push", "-q", b.s.Repo, "main", "main:refs/reef/go")
	}
	if l := b.said(); l != "" {
		t.Errorf("the log: %q", l)
	}
}
