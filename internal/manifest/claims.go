package manifest

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// What a new site.yaml claims that nothing in it can prove. Whoever writes the file, an agent mostly, writes also who is
// said to have said what. So a change of these words is shown to the person who approves it.

// Claim is a kind of such a change.
type Claim string

const (
	// ClaimSaid: a value is said to be a person's word (`from: talk`, or `by`), and wasn't before, or as another's.
	ClaimSaid Claim = "said"
	// ClaimSaidOther: as ClaimSaid, and the value is another one than before, or gone.
	ClaimSaidOther Claim = "said-other"
	// ClaimSettled: an `assumed`, a source in `others` or an `unverified` is gone.
	ClaimSettled Claim = "settled"
	// ClaimMoved: a value is another one or gone, and the design names no new source for it: its `about` says the same as
	// before, or less, or there is none.
	ClaimMoved Claim = "moved"
	// ClaimTweak: a tweak is a person's (`by: person`) and wasn't, or moves another value now, or its `min` or `max`
	// lets more through, than its own before or that of the tweak that moved the same value.
	ClaimTweak Claim = "tweak"
)

// Claimed is one such change.
type Claimed struct {
	Claim Claim
	At    string // the path in site.yaml
	What  string // the word that is gone, what of a tweak is another, or that a value is "gone"
	By    string // for ClaimSaid and ClaimSaidOther: who is named, "" for nobody
}

// maxClaimPath is how long a path in a Claimed gets.
const maxClaimPath = 300

// saidSections are the sections whose items can have `about`.
var saidSections = []string{"places", "devices", "networks", "instances", "units", "equipment", "links", "flows"}

// Claims compares two versions of site.yaml: nil is a file that isn't there. Each claim is counted in all, and shown has
// the first max of each kind, in the order of the file. It needs no valid design, only YAML that CheckYAML takes.
func Claims(was, is []byte, max int) (shown []Claimed, all map[Claim]int, err error) {
	c := claims{x: newFields(), sums: map[*yaml.Node][32]byte{}, max: max, all: map[Claim]int{}}
	a, err := claimDoc(was)
	if err != nil {
		return nil, nil, fmt.Errorf("before: %w", err)
	}
	b, err := claimDoc(is)
	if err != nil {
		return nil, nil, fmt.Errorf("after: %w", err)
	}
	c.sections(a, b)
	c.tweaks(a, b)
	return c.shown, c.all, nil
}

func claimDoc(b []byte) (*yaml.Node, error) {
	if b == nil {
		return nil, nil
	}
	if err := CheckYAML(b); err != nil {
		return nil, err
	}
	doc, err := docOf(b)
	if errors.Is(err, io.EOF) { // an empty file
		return nil, nil
	}
	return doc, err
}

type claims struct {
	x     *fields
	sums  map[*yaml.Node][32]byte
	max   int
	all   map[Claim]int
	shown []Claimed
}

// steps is a path, whose text is made only when it is shown.
type steps struct {
	up   *steps
	text string
}

func (s *steps) then(text string) *steps { return &steps{s, text} }

func (s *steps) String() string {
	var parts []string
	for ; s != nil; s = s.up {
		parts = append(parts, s.text)
	}
	var b strings.Builder
	for i := len(parts) - 1; i >= 0; i-- {
		if b.Len() > 0 && !strings.HasPrefix(parts[i], "[") {
			b.WriteByte('.')
		}
		b.WriteString(parts[i][:min(len(parts[i]), maxClaimPath)])
		if b.Len() > maxClaimPath {
			return strings.ToValidUTF8(b.String()[:maxClaimPath], "") + "…"
		}
	}
	return strings.ToValidUTF8(b.String(), "")
}

func (c *claims) add(k Claim, at *steps, what, by string) {
	if c.all[k]++; c.all[k] <= c.max {
		c.shown = append(c.shown, Claimed{k, at.String(), what, by})
	}
}

// sum is the same for two values that the decoder reads as the same, whatever their order of keys.
func (c *claims) sum(n *yaml.Node) [32]byte {
	n = real(n)
	if n == nil {
		return [32]byte{}
	}
	if s, ok := c.sums[n]; ok {
		return s
	}
	h := sha256.New()
	switch n.Kind {
	case yaml.MappingNode:
		fs := append([]field(nil), c.x.of(n)...)
		sort.Slice(fs, func(i, j int) bool { return fs[i].key < fs[j].key })
		for _, f := range fs {
			v := c.sum(f.val)
			fmt.Fprintf(h, "m%d:%s", len(f.key), f.key)
			h.Write(v[:])
		}
	case yaml.SequenceNode:
		for _, v := range n.Content {
			s := c.sum(v)
			h.Write([]byte("s"))
			h.Write(s[:])
		}
	default:
		fmt.Fprintf(h, "v%s:%s", n.ShortTag(), n.Value)
	}
	s := [32]byte(h.Sum(nil))
	c.sums[n] = s
	return s
}

func (c *claims) val(n *yaml.Node, key string) *yaml.Node {
	if n == nil {
		return nil
	}
	f, _ := c.x.get(n, key)
	return f.val
}

// text is a word that says something: "" for none, an empty one, and for what is no word.
func text(n *yaml.Node) string {
	if n == nil || n.Kind != yaml.ScalarNode || isNull(n) {
		return ""
	}
	return strings.TrimSpace(n.Value)
}

// claimItem is an item of a section. names are what it can be found by in the other version, the best first.
type claimItem struct {
	names []string
	at    string
	node  *yaml.Node
}

func (c *claims) items(section string, n *yaml.Node) []claimItem {
	var out []claimItem
	n = real(n)
	if n == nil {
		return nil
	}
	if n.Kind != yaml.SequenceNode {
		for _, f := range c.x.of(n) {
			out = append(out, claimItem{[]string{f.key, foldID(f.key)}, f.key, f.val})
		}
		return out
	}
	for i, v := range n.Content {
		v = real(v)
		names := []string{""}
		switch section {
		case "links":
			names = c.ends(v, "a", "b")
			if id := text(c.val(v, "id")); id != "" {
				names = append([]string{"id " + foldID(id)}, names...)
			} else {
				names = append(names[:1:1], names...)
			}
		case "flows":
			names = c.ends(v, "from", "to")
		}
		out = append(out, claimItem{names, "[" + strconv.Itoa(i) + "]", v})
	}
	return out
}

// ends names what has two ends: by them, and by them the other way round too.
func (c *claims) ends(n *yaml.Node, a, b string) []string {
	x, y := strconv.Quote(text(c.val(n, a))), strconv.Quote(text(c.val(n, b)))
	return []string{x + y, min(x, y) + max(x, y)}
}

// pairs finds for each old item the one that it is now, by its place in now, and -1 for none. Of those with the same
// name the first is the first.
func pairs(old, now []claimItem) []int {
	is, taken := make([]int, len(old)), make([]bool, len(now))
	for i := range is {
		is[i] = -1
	}
	for nth := range 3 {
		left := map[string][]int{}
		for i, x := range now {
			if !taken[i] && nth < len(x.names) {
				left[x.names[nth]] = append(left[x.names[nth]], i)
			}
		}
		for i, x := range old {
			if is[i] >= 0 || nth >= len(x.names) {
				continue
			}
			if l := left[x.names[nth]]; len(l) > 0 {
				is[i], taken[l[0]], left[x.names[nth]] = l[0], true, l[1:]
			}
		}
	}
	return is
}

func (c *claims) sections(a, b *yaml.Node) {
	has := map[string]bool{}
	for _, s := range saidSections {
		has[s] = true
	}
	// Any section can have items that are `unverified`.
	names, there := append([]string(nil), saidSections...), map[string]bool{}
	for _, f := range append(append([]field(nil), c.x.of(a)...), c.x.of(b)...) {
		if !has[f.key] && !there[f.key] && f.key != "tweaks" {
			there[f.key] = true
			names = append(names, f.key)
		}
	}
	for _, s := range names {
		top := (*steps)(nil).then(s)
		old, now := c.items(s, c.val(a, s)), c.items(s, c.val(b, s))
		if c.val(a, s) != nil && c.sum(c.val(a, s)) == c.sum(c.val(b, s)) {
			continue
		}
		was, other := make([]*yaml.Node, len(now)), make([]map[string]bool, len(now))
		for n, i := range pairs(old, now) {
			is := claimItem{at: old[n].at}
			if i >= 0 {
				is, was[i] = now[i], old[n].node
			}
			c.settled(top.then(is.at), old[n].node, is.node, has[s])
			if i >= 0 && has[s] {
				other[i] = c.moved(top.then(is.at), old[n].node, is.node)
			}
		}
		if has[s] {
			for i := range now {
				c.saidNew(top.then(now[i].at), was[i], now[i].node, other[i])
			}
		}
	}
}

// settled finds the marks of a doubt that are gone. An item that is gone took its own along.
func (c *claims) settled(at *steps, was, is *yaml.Node, about bool) {
	if text(c.val(was, "unverified")) != "" && text(c.val(is, "unverified")) == "" {
		c.add(ClaimSettled, at, "unverified", "")
	}
	if !about {
		return
	}
	now := c.val(is, "about")
	for _, f := range c.x.of(c.val(was, "about")) {
		p, n := at.then("about").then(f.key), c.val(now, f.key)
		if text(c.val(f.val, "assumed")) != "" && text(c.val(n, "assumed")) == "" {
			c.add(ClaimSettled, p, "assumed", "")
		}
		o := c.val(f.val, "others")
		if o == nil || o.Kind != yaml.SequenceNode {
			continue
		}
		left := map[[32]byte]int{}
		if m := c.val(n, "others"); m != nil {
			for _, v := range m.Content {
				left[c.sum(v)]++
			}
		}
		for _, v := range o.Content {
			if s := c.sum(v); left[s] > 0 {
				left[s]--
				continue
			}
			c.add(ClaimSettled, p, "others", "")
			break
		}
	}
}

// saidNew finds the values that are said to be a person's word and weren't before. other has the keys of its `about`
// whose value is another one now (moved).
func (c *claims) saidNew(at *steps, was, is *yaml.Node, other map[string]bool) {
	before := c.val(was, "about")
	for _, f := range c.x.of(c.val(is, "about")) {
		p, old := at.then("about").then(f.key), c.val(before, f.key)
		from, by := text(c.val(f.val, "from")), text(c.val(f.val, "by"))
		if from == "talk" || by != "" {
			same := old != nil
			for _, k := range []string{"from", "by", "ref"} {
				same = same && text(c.val(old, k)) == text(c.val(f.val, k))
			}
			if !same && other[f.key] {
				c.add(ClaimSaidOther, p, "", by)
			} else if !same {
				c.add(ClaimSaid, p, "", by)
			}
		}
		o := c.val(f.val, "others")
		if o == nil || o.Kind != yaml.SequenceNode {
			continue
		}
		had := map[[32]byte]bool{}
		if m := c.val(old, "others"); m != nil {
			for _, v := range m.Content {
				had[c.sum(v)] = true
			}
		}
		for i, v := range o.Content {
			if text(c.val(real(v), "from")) == "talk" && !had[c.sum(v)] {
				c.add(ClaimSaid, p.then("others").then("["+strconv.Itoa(i)+"]"), "", "")
			}
		}
	}
}

// says tells whether now names a source that old didn't: one that only leaves words out doesn't.
func (c *claims) says(old, now *yaml.Node) bool {
	for _, k := range []string{"from", "by", "ref", "assumed"} {
		if t := text(c.val(now, k)); t != "" && t != text(c.val(old, k)) {
			return true
		}
	}
	return false
}

// moved finds the values that are others now and for which the change names no new source. A value without an `about` of
// its own goes by that of the whole item. One that had its own and lost it goes by nothing.
//
// other has each key of the new `about` that speaks of a value that is another one or gone, whatever its source is.
// A value that is added to an item is none; one that is added within a value that has such a key is.
func (c *claims) moved(at *steps, was, is *yaml.Node) (other map[string]bool) {
	other = map[string]bool{}
	a, b := c.val(was, "about"), c.val(is, "about")
	// told says whether something new is said of the value at path, when up says so of what it is in.
	told := func(path string, up bool) bool {
		if path == "" || len(path) > maxPath {
			return up
		}
		old, now := c.val(a, path), c.val(b, path)
		if now != nil {
			for up := path; old == nil; old = c.val(a, up) { // what it went by before: a copy of that is no new source
				i := strings.LastIndexAny(up, ".[")
				if i <= 0 {
					old = c.val(a, ".")
					break
				}
				up = up[:i]
			}
			return c.says(old, now)
		}
		return old == nil && up
	}
	own := func(path string) bool { return path != "" && len(path) <= maxPath && c.val(b, path) != nil }
	var walk func(at *steps, path string, x, y *yaml.Node, up bool, by string) // by is the key that speaks of it
	walk = func(at *steps, path string, x, y *yaml.Node, up bool, by string) {
		x, y = real(x), real(y)
		if x == nil || y != nil && c.sum(x) == c.sum(y) {
			return
		}
		up = told(path, up)
		if own(path) {
			by = path
		}
		join := func(key string) string { // over maxPath no `about` can name it
			if len(path) > maxPath || len(key) > maxPath {
				return strings.Repeat("x", maxPath+1)
			}
			if path == "" || strings.HasPrefix(key, "[") {
				return path + key
			}
			return path + "." + key
		}
		maps := y != nil && x.Kind == yaml.MappingNode && y.Kind == yaml.MappingNode
		lists := y != nil && x.Kind == yaml.SequenceNode && y.Kind == yaml.SequenceNode && !(isValue(x) && isValue(y)) && len(x.Content) == len(y.Content)
		if !maps && !lists {
			other[by] = true
		}
		if maps && by != "." {
			for _, f := range c.x.of(y) {
				if c.val(x, f.key) == nil && !own(join(f.key)) {
					other[by] = true
				}
			}
		}
		if !up && !maps && !lists {
			what := ""
			if y == nil {
				what = "gone"
			}
			c.add(ClaimMoved, at, what, "")
			return
		}
		// Also of a value that something new is said of: a part of it can have had a source of its own.
		for _, f := range c.x.of(x) {
			if path == "" && itemWords[f.key] {
				continue
			}
			walk(at.then(f.key), join(f.key), f.val, c.val(y, f.key), up, by)
		}
		if x.Kind == yaml.SequenceNode {
			for i, v := range x.Content {
				var w *yaml.Node
				if y != nil && y.Kind == yaml.SequenceNode && i < len(y.Content) {
					w = y.Content[i]
				}
				n := "[" + strconv.Itoa(i) + "]"
				walk(at.then(n), join(n), v, w, up, by)
			}
		}
	}
	walk(at, "", was, is, c.says(c.val(a, "."), c.val(b, ".")), ".")
	return other
}

// tweaks finds the tweaks that are said to be a person's and weren't, and the limits that let more through.
func (c *claims) tweaks(a, b *yaml.Node) {
	list := func(doc *yaml.Node) []*yaml.Node {
		if n := c.val(doc, "tweaks"); n != nil && n.Kind == yaml.SequenceNode {
			return n.Content
		}
		return nil
	}
	was, moved := map[string]*yaml.Node{}, map[string]*yaml.Node{} // by id, and by the value that it moves
	for _, n := range list(a) {
		if set := text(c.val(real(n), "set")); moved[set] == nil {
			moved[set] = real(n)
		}
		if id := foldID(text(c.val(real(n), "id"))); was[id] == nil {
			was[id] = real(n)
		}
	}
	for i, n := range list(b) {
		n = real(n)
		at := (*steps)(nil).then("tweaks").then("[" + strconv.Itoa(i) + "]")
		if id := text(c.val(n, "id")); id != "" {
			at = (*steps)(nil).then("tweaks").then(id)
		}
		old := was[foldID(text(c.val(n, "id")))]
		if text(c.val(n, "by")) == "person" {
			switch {
			case old == nil || text(c.val(old, "by")) != "person":
				c.add(ClaimTweak, at, "by: person", "")
			case text(c.val(old, "set")) != text(c.val(n, "set")):
				c.add(ClaimTweak, at, "set", "")
			}
		}
		// A tweak with another id, or that moves another value now, is held to the one that moved that value before.
		for _, k := range []string{"min", "max"} {
			for _, o := range []*yaml.Node{old, moved[text(c.val(n, "set"))]} {
				if wider(k, text(c.val(o, k)), text(c.val(n, k))) {
					c.add(ClaimTweak, at, k, "")
					break
				}
			}
		}
	}
}

// wider says whether the limit lets more through than it did. One that can't be compared does when it is another.
func wider(k, was, is string) bool {
	if was == is || was == "" {
		return false // there was no limit
	}
	if is == "" {
		return true
	}
	x, err1 := strconv.ParseFloat(was, 64)
	y, err2 := strconv.ParseFloat(is, 64)
	if err1 != nil || err2 != nil {
		d, err1 := ParseAge(was)
		e, err2 := ParseAge(is)
		if err1 != nil || err2 != nil {
			return true
		}
		x, y = float64(d), float64(e)
	}
	if k == "min" {
		return !(y >= x)
	}
	return !(y <= x)
}
