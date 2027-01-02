package boxserve

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// What a fetch asks for is read before git gets it, as git's own hiding is of refs alone. Asked by its id, git hands out a
// file, a folder or a tag that is under no shown ref. With include-tag it adds tags that are hidden, and its answer to
// deepen-not says where a hidden branch left main. A caller who says that his history is cut short at a hidden commit, and
// wants it whole, gets all that is below that one. So only what Reef's own fetches send is let through: see readAsk.

const (
	// maxWants is the most that one fetch asks for. A follower asks for the refs that it is shown.
	maxWants = 1000
	maxLines = 100_000
	// maxPkt is git's own limit for a line, with the four digits of its length.
	maxPkt = 65520
)

var (
	wantRe = regexp.MustCompile(`^want ([0-9a-f]{40}|[0-9a-f]{64})((?: [!-~]+)*)$`)
	haveRe = regexp.MustCompile(`^have (?:[0-9a-f]{40}|[0-9a-f]{64})$`)
)

// asks are the words that git's fetch adds to its first want: yes for one that has a value. Git always names deepen-since and
// deepen-not there, which does nothing without the line of that name.
var asks = map[string]bool{"multi_ack": false, "multi_ack_detailed": false, "no-done": false, "side-band": false, "side-band-64k": false, "thin-pack": false,
	"ofs-delta": false, "no-progress": false, "deepen-since": false, "deepen-not": false, "agent": true, "object-format": true, "session-id": true}

// readAsk reads a fetch in the only form of it that git gets here, protocol 0 or 1: the wants, and that they are wanted without
// what is before them (deepen 1, a look at the go-ahead), a flush, then what the caller has, and done. It gives the ids that
// are wanted. Every line that isn't known is an error, which says nothing of what was in it.
func readAsk(in []byte) (wants []string, err error) {
	if string(in) == "0000" { // git's try whether it may ask at all
		return nil, nil
	}
	second := false // after the first flush
	for n := 0; len(in) > 0; n++ {
		if n == maxLines {
			return nil, errors.New("it has too many lines")
		}
		line, rest, err := cutPkt(in)
		if err != nil {
			return nil, err
		}
		in = rest
		switch m := wantRe.FindStringSubmatch(line); {
		case line == "": // a flush
			second = true
		case second && line == "done":
			if len(in) > 0 {
				return nil, errors.New("it goes on after its end")
			}
		case second && haveRe.MatchString(line):
		case second:
			return nil, errors.New("it has a line that Reef's fetches don't send")
		case m != nil:
			if len(wants) == maxWants {
				return nil, errors.New("it wants too much at once")
			}
			if m[2] != "" && len(wants) > 0 {
				return nil, errors.New("it has its words in the wrong place")
			}
			for _, w := range strings.Fields(m[2]) {
				name, _, value := strings.Cut(w, "=")
				if has, ok := asks[name]; !ok || has != value {
					return nil, errors.New("it has a word that Reef's fetches don't send, such as include-tag")
				}
			}
			wants = append(wants, m[1])
		case line == "deepen 1":
		default:
			return nil, errors.New("it has a line that Reef's fetches don't send, such as shallow or deepen-not")
		}
	}
	if !second || len(wants) == 0 {
		return nil, errors.New("it isn't whole")
	}
	return wants, nil
}

// cutPkt takes the first line off in, as git's packets have them: "" for a flush. A line of nothing is an error.
func cutPkt(in []byte) (line string, rest []byte, err error) {
	bad := errors.New("it isn't in git's form")
	if len(in) < 4 {
		return "", nil, bad
	}
	n := 0
	for _, c := range in[:4] {
		d := strings.IndexByte("0123456789abcdef", c)
		if d < 0 {
			return "", nil, bad
		}
		n = n<<4 | d
	}
	if n == 0 {
		return "", in[4:], nil
	}
	if n < 5 || n > maxPkt || n > len(in) {
		return "", nil, bad
	}
	line = strings.TrimSuffix(string(in[4:n]), "\n")
	if line == "" {
		return "", nil, bad
	}
	return line, in[n:], nil
}

// notCommit is the first of these ids that isn't one of a commit in the copy, "" if all are. Which commits are handed out is
// git's to say, and it does so by the refs that are shown. Of anything else it would say yes.
func (g *gitCopy) notCommit(ctx context.Context, ids []string) (string, error) {
	var out bytes.Buffer
	_, err := g.run(ctx, strings.NewReader(strings.Join(ids, "\n")+"\n"), &out, g.args("--git-dir="+g.dir, "cat-file", "--batch-check=%(objectname) %(objecttype)"))
	if err != nil {
		return "", err
	}
	lines := strings.Split(out.String(), "\n")
	if len(lines) != len(ids)+1 {
		return "", errors.New("git didn't say what each id is")
	}
	for i, id := range ids {
		if lines[i] != id+" commit" {
			return id, nil
		}
	}
	return "", nil
}

// notOurs is git's own answer to the want of an id that it doesn't know or doesn't hand out.
func notOurs(id string) string {
	s := "ERR upload-pack: not our ref " + id
	return fmt.Sprintf("%04x%s", len(s)+4, s)
}
