package lab_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/joyautomation/reef/internal/designtree"
	"github.com/joyautomation/reef/internal/gap"
	"github.com/joyautomation/reef/internal/lab"
	"github.com/joyautomation/reef/internal/manifest"
	"github.com/joyautomation/reef/internal/purity"
)

var update = flag.Bool("update", false, "rewrite the golden reports in testdata/")

const (
	designDir = "testdata/lab-site"
	goldenDir = "testdata"
)

func load(t *testing.T) *lab.Design {
	t.Helper()
	d, err := lab.Load(os.DirFS(designDir))
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestScenariosDeclared(t *testing.T) {
	d := load(t)
	want := []string{"baseline", "missing-node", "wrong-firmware", "wrong-bios", "vlan-drift", "plc-check", "guest-stopped", "guest-colocated", "guest-absent", "guest-wrong-kind", "guest-wrong-host", "node-notready", "failed-test",
		"stale-capture", "unverified", "unsigned-manual", "unreadable", "unreadable-run", "everything"}
	var got []string
	for _, s := range d.Scenarios {
		got = append(got, s.Name)
	}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("scenarios %v, want %v", got, want)
	}
}

// rendered is what one scenario renders, and the report that the gap check makes of it.
type rendered struct {
	files  lab.Files
	design string // the design's folder, in a git repository of the test's own
	report *gap.Report
}

var (
	mu    sync.Mutex
	made  = map[string]*rendered{}
	repos = map[string]string{} // the design's files, hashed -> its folder
	tmp   string
)

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "reef-lab-test-")
	if err != nil {
		panic(err)
	}
	tmp = dir
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

// git runs git in dir with an environment of its own: no setting of the user or the system is read.
func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "core.autocrlf=false", "-c", "core.hooksPath=/dev/null",
		"-c", "commit.gpgsign=false"}, args...)...)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + tmp, "XDG_CONFIG_HOME=" + tmp, "LC_ALL=C",
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_ATTR_NOSYSTEM=1", "GIT_TEMPLATE_DIR=",
		"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@lab.invalid",
		"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@lab.invalid"}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// repo writes a design into a folder of its own and commits it, so that its units have the
// committed trees that the applied check asks for. The same files share one folder.
func repo(t *testing.T, design map[string][]byte) string {
	t.Helper()
	names := make([]string, 0, len(design))
	for n := range design {
		names = append(names, n)
	}
	sort.Strings(names)
	h := sha256.New()
	for _, n := range names {
		fmt.Fprintf(h, "%s %d\x00%s", n, len(design[n]), design[n])
	}
	key := hex.EncodeToString(h.Sum(nil))
	if dir, ok := repos[key]; ok {
		return dir
	}
	root := filepath.Join(tmp, key)
	dir := filepath.Join(root, "design")
	for _, n := range names {
		p := filepath.Join(dir, filepath.FromSlash(n))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, design[n], 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git(t, root, "init", "-q")
	git(t, root, "add", "-A", "-f")
	git(t, root, "commit", "-qm", "the design")
	repos[key] = dir
	return dir
}

// under is the part of a rendered tree below prefix.
func under(files lab.Files, prefix string) fstest.MapFS {
	out := fstest.MapFS{}
	for p, b := range files {
		if rest, ok := strings.CutPrefix(p, prefix); ok {
			out[rest] = &fstest.MapFile{Data: b, Mode: 0o644}
		}
	}
	return out
}

func designFiles(t *testing.T) map[string][]byte {
	t.Helper()
	out := map[string][]byte{}
	fsys := os.DirFS(designDir)
	err := fs.WalkDir(fsys, ".", func(p string, e fs.DirEntry, err error) error {
		// scenarios.yaml is the renderer's input, and part of the design folder all the same.
		if err != nil || e.IsDir() {
			return err
		}
		out[p], err = fs.ReadFile(fsys, p)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func scenario(t *testing.T, name string) lab.Scenario {
	t.Helper()
	for _, sc := range load(t).Scenarios {
		if sc.Name == name {
			return sc
		}
	}
	t.Fatalf("no scenario %s", name)
	return lab.Scenario{}
}

// run renders a scenario and makes its gap report, once for all tests.
func run(t *testing.T, name string) *rendered {
	t.Helper()
	mu.Lock()
	defer mu.Unlock()
	if r, ok := made[name]; ok {
		return r
	}
	sc := scenario(t, name)
	files, err := load(t).Build(sc)
	if err != nil {
		t.Fatal(err)
	}
	design := designFiles(t)
	if over := under(files, "design/"); len(over) > 0 { // the scenario marks the design
		design = map[string][]byte{}
		for p, f := range over {
			design[p] = f.Data
		}
	}
	dir := repo(t, design)
	at, err := time.Parse(time.RFC3339, sc.At)
	if err != nil {
		t.Fatal(err)
	}
	rep, err := gap.Run(os.DirFS(dir), under(files, "captures/"), under(files, "results/"), at, gap.MaxAges{},
		gap.WithUnitTrees(designtree.ForDir(dir, os.DirFS(dir))))
	if err != nil {
		t.Fatal(err)
	}
	r := &rendered{files: files, design: dir, report: rep}
	made[name] = r
	return r
}

// golden is the file that holds a scenario's report: the whole `reef gap --json` of the baseline,
// and of every other scenario only what differs from the baseline's.
func golden(name string) string {
	if name == "baseline" {
		return filepath.Join(goldenDir, name, "gap.json")
	}
	return filepath.Join(goldenDir, name, "from-baseline.json")
}

// reportParts splits a report into its top-level fields without the findings, and the findings by ID.
func reportParts(t *testing.T, name string) (map[string]json.RawMessage, map[string]json.RawMessage) {
	t.Helper()
	b, err := run(t, name).report.JSON()
	if err != nil {
		t.Fatal(err)
	}
	var top map[string]json.RawMessage
	var list []json.RawMessage
	if err := json.Unmarshal(b, &top); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(top["findings"], &list); err != nil {
		t.Fatal(err)
	}
	delete(top, "findings")
	findings, last := map[string]json.RawMessage{}, ""
	for _, raw := range list {
		var f struct{ ID string }
		if err := json.Unmarshal(raw, &f); err != nil {
			t.Fatal(err)
		}
		// With the IDs in order and each one once, the baseline and the difference say the
		// whole list.
		if f.ID <= last {
			t.Fatalf("%s: finding %q comes after %q", name, f.ID, last)
		}
		findings[f.ID], last = raw, f.ID
	}
	return top, findings
}

// same says whether two JSON values are the same text, but for the spaces between.
func same(t *testing.T, a, b json.RawMessage) bool {
	t.Helper()
	var x, y bytes.Buffer
	for _, c := range []struct {
		to   *bytes.Buffer
		from json.RawMessage
	}{{&x, a}, {&y, b}} {
		if len(c.from) > 0 {
			if err := json.Compact(c.to, c.from); err != nil {
				t.Fatal(err)
			}
		}
	}
	return bytes.Equal(x.Bytes(), y.Bytes())
}

// fromBaseline is what differs in a scenario's report from the baseline's: the top-level fields
// that changed (null: gone), and each finding that is added, gone (as the baseline has it) or
// changed (as it is now), whole and in the order of the IDs.
func fromBaseline(t *testing.T, name string) []byte {
	t.Helper()
	baseTop, base := reportParts(t, "baseline")
	top, now := reportParts(t, name)
	diff := struct {
		Fields  map[string]json.RawMessage `json:"fields"`
		Added   []json.RawMessage          `json:"added"`
		Gone    []json.RawMessage          `json:"gone"`
		Changed []json.RawMessage          `json:"changed"`
	}{map[string]json.RawMessage{}, []json.RawMessage{}, []json.RawMessage{}, []json.RawMessage{}}
	for k, v := range top {
		if !same(t, v, baseTop[k]) {
			diff.Fields[k] = v
		}
	}
	for k := range baseTop {
		if _, ok := top[k]; !ok {
			diff.Fields[k] = json.RawMessage("null")
		}
	}
	ids := make([]string, 0, len(now)+len(base))
	for id := range now {
		ids = append(ids, id)
	}
	for id := range base {
		if _, ok := now[id]; !ok {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	for _, id := range ids {
		was, before := base[id]
		is, after := now[id]
		switch {
		case !before:
			diff.Added = append(diff.Added, is)
		case !after:
			diff.Gone = append(diff.Gone, was)
		case !same(t, was, is):
			diff.Changed = append(diff.Changed, is)
		}
	}
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	if err := enc.Encode(diff); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

// The same inputs render the same bytes.
func TestBuildDeterministic(t *testing.T) {
	d := load(t)
	for _, sc := range d.Scenarios {
		a, err := d.Build(sc)
		if err != nil {
			t.Fatal(err)
		}
		b, err := d.Build(sc)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(a, b) {
			t.Errorf("%s: two renders differ", sc.Name)
		}
	}
}

// The golden report of each scenario (see golden).
func TestGapGolden(t *testing.T) {
	declared := map[string]bool{}
	for _, sc := range load(t).Scenarios {
		declared[golden(sc.Name)] = true
		var got []byte
		if sc.Name == "baseline" {
			b, err := run(t, sc.Name).report.JSON()
			if err != nil {
				t.Fatal(err)
			}
			got = b
		} else {
			got = fromBaseline(t, sc.Name)
		}
		if *update {
			if err := os.MkdirAll(filepath.Dir(golden(sc.Name)), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(golden(sc.Name), got, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		want, err := os.ReadFile(golden(sc.Name))
		if err != nil {
			t.Fatalf("%v (run: go test ./internal/lab -update)", err)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("%s differs; read the diff, then go test ./internal/lab -update", golden(sc.Name))
		}
	}
	all, err := filepath.Glob(filepath.Join(goldenDir, "*", "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range all {
		if !declared[p] && filepath.Dir(p) != designDir {
			t.Errorf("%s: no scenario's golden report", p)
		}
	}
}

// Every ID in every report obeys the ID rule, so a badly escaped name cannot reach a golden one.
func TestIDsObeyRule(t *testing.T) {
	n := 0
	for _, sc := range load(t).Scenarios {
		seen := map[string]bool{}
		for _, f := range run(t, sc.Name).report.Findings {
			n++
			if !gap.ValidID(f.ID) || seen[f.ID] {
				t.Errorf("%s: bad or duplicate ID %q", sc.Name, f.ID)
			}
			seen[f.ID] = true
		}
	}
	if n == 0 {
		t.Fatal("no findings checked")
	}
}

// The tests that fail in the results of each scenario.
func TestScenarioResults(t *testing.T) {
	d := load(t)
	fails := map[string]string{
		"baseline":        "",
		"missing-node":    "hw-01,hw-02,hw-03,hw-04",
		"wrong-firmware":  "hw-02",
		"wrong-bios":      "hw-03",
		"vlan-drift":      "net-01,net-03",
		"failed-test":     "hw-04",
		"stale-capture":   "",
		"unsigned-manual": "",
		"unverified":      "",
		"everything":      "hw-01,hw-02,hw-03,hw-04,net-01,net-03",
	}
	for _, sc := range d.Scenarios {
		want, ok := fails[sc.Name]
		if !ok {
			continue
		}
		files, err := d.Build(sc)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for p, b := range files {
			if !strings.HasSuffix(p, "results.json") {
				continue
			}
			var rf struct {
				Results []struct{ ID, Status string }
			}
			if err := json.Unmarshal(b, &rf); err != nil {
				t.Fatal(err)
			}
			for _, r := range rf.Results {
				if r.Status == "FAIL" {
					got = append(got, r.ID)
				}
			}
		}
		if g := strings.Join(sorted(got), ","); g != want {
			t.Errorf("%s: failing tests %q, want %q", sc.Name, g, want)
		}
	}
}

func TestManualSigning(t *testing.T) {
	d := load(t)
	for _, sc := range d.Scenarios {
		files, _ := d.Build(sc)
		b := files["results/2026-12-12T110000Z/results.json"]
		if sc.Name == "unreadable-run" {
			b = files["results/2026-12-11T110000Z/results.json"]
		}
		for _, id := range []string{"site-01", "site-02"} {
			signed := false
			for _, s := range sc.Sign {
				signed = signed || s == id
			}
			if has := bytes.Contains(b, []byte(`"`+id+`"`)); has != signed && sc.Name != "unreadable-run" {
				t.Errorf("%s: %s signed=%v but results has it=%v", sc.Name, id, signed, has)
			}
		}
	}
}

func TestStaleAndBadEvidenceShapes(t *testing.T) {
	d := load(t)
	byName := map[string]lab.Scenario{}
	for _, s := range d.Scenarios {
		byName[s.Name] = s
	}
	files, _ := d.Build(byName["stale-capture"])
	for p := range files {
		if strings.Contains(p, "/node1/") && !strings.Contains(p, "2026-12-03T120000Z") {
			t.Errorf("stale node1 capture at the wrong time: %s", p)
		}
	}
	files, _ = d.Build(byName["unreadable"])
	if string(files["captures/redfish-inventory/v1/node2/2026-12-12T110000Z/capture.json"]) != "{not json\n" {
		t.Error("unreadable: newer node2 capture.json is not corrupt")
	}
	if _, ok := files["captures/redfish-inventory/v1/node2/2026-12-11T110000Z/Bios.json"]; !ok {
		t.Error("unreadable: no older good node2 capture")
	}
	files, _ = d.Build(byName["unreadable-run"])
	if len(files["results/2026-12-12T110000Z/results.json"]) == 0 || json.Valid(files["results/2026-12-12T110000Z/results.json"]) {
		t.Error("unreadable-run: newer run should be malformed")
	}
	if !json.Valid(files["results/2026-12-11T110000Z/results.json"]) {
		t.Error("unreadable-run: older run should be valid")
	}
	files, _ = d.Build(byName["unverified"])
	if !bytes.Contains(files["design/site.yaml"], []byte("unverified: "+lab.UnverifiedReason)) {
		t.Error("unverified: overlay does not mark sw2")
	}
}

var (
	ipv4Re    = regexp.MustCompile(`\b\d{1,3}\.\d{1,3}\.\d{1,3}\.\d{1,3}\b`)
	ipv6Re    = regexp.MustCompile(`(?i)([0-9a-f]{0,4}:){3,7}[0-9a-f]{0,4}|[0-9a-f]+::[0-9a-f]*|::[0-9a-f]+`)
	macRe     = regexp.MustCompile(`(?i)\b([0-9a-f]{2}[:-]){5}[0-9a-f]{2}\b`)
	hostRe    = regexp.MustCompile(`\b[a-z0-9-]+(\.[a-z0-9-]+)*\.(com|net|org|io|local|lan|edu|gov|co|us|de|uk|invalid)([^A-Za-z0-9-]|$)`)
	serialKey = `(?i)"?(serial\w*|service.?tag|asset.?tag|uuid|sn)"?\s*[:=]\s*"?([^",\s]+)`
	serialRe  = regexp.MustCompile(serialKey)
	// names: the value of a Name, Id, HostName key or a hostname line must be on this list.
	nameRe      = regexp.MustCompile(`(?im)"(?:name|id|hostname)"\s*:\s*"([^"]*)"|^\s*hostname:?\s+(\S+)`)
	allowedName = regexp.MustCompile(`^(node[1-3](-bmc)?|sw[1-2]|1|Bios|BIOS|BMC|BIOS Configuration|Firmware Inventory|ReefSim|SIM-1U|Transfer station|pump|flow|level|mixer|suction|discharge|st/compile|kc1|kw1|historian|gateway|spare|web|logger|cache|default|kube-node-lease|kube-public|kube-system|coredns|\{\{\.Hostname\}\})$`)
)

// syntheticProblems returns what in s is not synthetic: addresses outside 10.99.0.0/16 (and
// netmasks), any IPv6 address, MACs, hostnames other than the allowed names, a domain (the
// lab's own domain lab.invalid is allowed), and serial-like values without the SIM- prefix.
func syntheticProblems(name, s string) []string {
	var out []string
	for _, ip := range ipv4Re.FindAllString(s, -1) {
		if !strings.HasPrefix(ip, "10.99.") && !strings.HasPrefix(ip, "255.255.255.") {
			out = append(out, "address "+ip+" outside 10.99.0.0/16")
		}
	}
	for _, ip := range ipv6Re.FindAllString(s, -1) {
		out = append(out, "IPv6-like address "+ip)
	}
	if m := macRe.FindString(s); m != "" {
		out = append(out, "MAC address "+m)
	}
	for _, m := range hostRe.FindAllStringSubmatch(s, -1) {
		d := strings.TrimRight(m[0], " \n,\"':/")
		// lab.invalid is the lab's domain; kubernetes.io is the Kubernetes API's own label domain.
		if !strings.HasSuffix(d, "lab.invalid") && !strings.HasSuffix(d, "kubernetes.io") && !strings.HasSuffix(d, "kubernetes.io/") {
			out = append(out, "domain "+m[0])
		}
	}
	for _, m := range serialRe.FindAllStringSubmatch(s, -1) {
		if !strings.HasPrefix(m[2], "SIM-") {
			out = append(out, "serial-like "+m[1]+"="+m[2]+" does not start SIM-")
		}
	}
	if base := filepath.Base(name); base == "gap.json" || base == "from-baseline.json" || base == "results.json" || base == "capture.json" {
		return out // ids there are test and finding IDs, not device names
	}
	for _, m := range nameRe.FindAllStringSubmatch(s, -1) {
		v := m[1] + m[2]
		if !allowedName.MatchString(v) {
			out = append(out, "name "+v+" is not on the allow-list")
		}
	}
	return out
}

// The design, what it renders and the goldens hold only synthetic values.
func TestSyntheticOnly(t *testing.T) {
	check := func(name string, b []byte) {
		for _, pr := range syntheticProblems(name, string(b)) {
			t.Errorf("%s: %s", name, pr)
		}
	}
	for p, b := range designFiles(t) {
		check(p, b)
	}
	for _, sc := range load(t).Scenarios {
		for p, b := range run(t, sc.Name).files {
			check(sc.Name+"/"+p, b)
		}
		b, err := os.ReadFile(golden(sc.Name))
		if err != nil {
			t.Fatal(err)
		}
		check(golden(sc.Name), b)
	}
}

// The scan has to be able to fail: prove it on known-bad strings, and on good ones.
func TestSyntheticPatternsBite(t *testing.T) {
	bad := map[string]string{
		"a.txt":  "ip address 192.168.1.5 255.255.255.0",
		"b.json": `{"host": "plc.example.com"}`,
		"c.txt":  "link 00:1a:2b:3c:4d:5e",
		"d.json": `{"SerialNumber": "ABC123"}`,
		"e.json": `{"UUID": "11111111-2222"}`,
		"f.txt":  "Service Tag: 7XK9",
		"g.txt":  "addr fe80::1234:5678",
		"h.txt":  "addr 2001:db8:0:0:0:0:0:1",
		"i.json": `{"Name": "Dell R640"}`,
		"j.txt":  "hostname acme-plant-3",
		"k.json": `{"Id": "real-device"}`,
		"l.txt":  "asset tag = A-77",
		"m.json": `{"HostName": "bmc.corp.net"}`,
	}
	for name, s := range bad {
		if len(syntheticProblems(name, s)) == 0 {
			t.Errorf("%s not caught: %q", name, s)
		}
	}
	good := `{"Name": "node1-bmc", "SerialNumber": "SIM-N1-0001", "Id": "BIOS"}
hostname sw1
ip address 10.99.10.2 255.255.255.0
time 2026-12-12T11:00:00Z host lab.invalid`
	if p := syntheticProblems("good.json", good); len(p) != 0 {
		t.Errorf("false positive: %v", p)
	}
}

var purityRule = purity.Rule{
	Allow: map[string]bool{
		"bytes": true, "crypto/sha1": true, "encoding/hex": true,
		"encoding/json": true, "fmt": true, "io/fs": true, "path": true, "sort": true,
		"strconv": true, "strings": true, "text/template": true, "time": true, "gopkg.in/yaml.v3": true, "net/netip": true,
		"github.com/joyautomation/reef/internal/swconf": true, "github.com/joyautomation/reef/internal/manifest": true,
		"github.com/joyautomation/reef/internal/yamlfile": true,
	},
	SelfPrefix: "github.com/joyautomation/reef/internal/lab",
	DepsArg:    ".",
}

func TestPurityRuleCatchesViolations(t *testing.T) { purityRule.SelfTest(t) }

// internal/lab renders; it must not reach the network, process, clock or environment.
func TestPurity(t *testing.T) { purityRule.Check(t) }

func sorted(s []string) []string {
	out := append([]string(nil), s...)
	sort.Strings(out)
	return out
}

// ---- explicit per-scenario assertions ----
//
// The goldens are rewritten by -update; these checks say what the scenarios must mean, whatever
// the goldens hold.

func gapFor(t *testing.T, name string) map[string]gap.Finding {
	t.Helper()
	out := map[string]gap.Finding{}
	for _, f := range run(t, name).report.Findings {
		out[f.ID] = f
	}
	return out
}

func wantStatus(t *testing.T, scenario string, want map[string]string, rest string) {
	t.Helper()
	got := gapFor(t, scenario)
	for id, f := range got {
		w, ok := want[id]
		if !ok {
			w = rest
		}
		if f.Status != w {
			t.Errorf("%s: %s is %s, want %s", scenario, id, f.Status, w)
		}
	}
	for id := range want {
		if _, ok := got[id]; !ok {
			t.Errorf("%s: no finding %s", scenario, id)
		}
	}
}

// uvIDs lists the findings of a scenario's sw2 switch as unverified (sw2 is marked unverified).
func uvIDs(t *testing.T, scenario string) map[string]string {
	out := map[string]string{}
	for id := range gapFor(t, scenario) {
		if strings.HasPrefix(id, "switch/sw2/") {
			out[id] = "unverified"
		}
	}
	return out
}

// bmcIDs are the bmc findings of one node in the lab design.
func bmcIDs(node, status string) map[string]string {
	out := map[string]string{}
	for _, c := range []string{"present", "serial", "firmware/bios", "firmware/bmc", "bios/secureboot", "power-restore", "ntp"} {
		out["bmc/"+node+"/"+c] = status
	}
	return out
}

// merge returns the union of status maps (later maps win).
func merge(ms ...map[string]string) map[string]string {
	out := map[string]string{}
	for _, m := range ms {
		for k, v := range m {
			out[k] = v
		}
	}
	return out
}

func TestScenarioFindings(t *testing.T) {
	wantStatus(t, "baseline", nil, "ok")
	// missing-node: every bmc/node3/* finding is unreachable (and fresh: the capture is new).
	wantStatus(t, "missing-node", merge(bmcIDs("node3", "unreachable"), map[string]string{
		"baseline/hw-01/result": "failed", "baseline/hw-02/result": "failed",
		"baseline/hw-03/result": "failed", "baseline/hw-04/result": "failed"}), "ok")
	for id, f := range gapFor(t, "missing-node") {
		if strings.HasPrefix(id, "bmc/node3/") && (f.Freshness != "fresh" || !f.Open) {
			t.Errorf("missing-node: %s freshness %s open %v", id, f.Freshness, f.Open)
		}
	}
	// wrong-firmware: BIOS 9.2 on node2, expected 9.4; the BMC firmware on the same node stays ok.
	wantStatus(t, "wrong-firmware", merge(map[string]string{"bmc/node2/firmware/bios": "differs"},
		map[string]string{"baseline/hw-02/result": "failed"}), "ok")
	if f := gapFor(t, "wrong-firmware")["bmc/node2/firmware/bios"]; f.Expected != "9.4" || f.Observed != "9.2" {
		t.Errorf("wrong-firmware: expected %q observed %q", f.Expected, f.Observed)
	}
	// vlan-drift: GigaEthernet0/3 moved to VLAN 10 and a vlan 30 added; a block the design lacks on
	// a declared switch is differs (not unexpected).
	wantStatus(t, "vlan-drift", map[string]string{
		"switch/sw1/config/interface_20gigaethernet0_2f3": "differs", "switch/sw1/config/vlan_2030": "differs",
		"baseline/net-01/result": "failed", "baseline/net-03/result": "failed"}, "ok")
	vd := gapFor(t, "vlan-drift")
	if f := vd["switch/sw1/config/interface_20gigaethernet0_2f3"]; !strings.Contains(f.Expected, "switchport access vlan 20") || !strings.Contains(f.Observed, "switchport access vlan 10") {
		t.Errorf("vlan-drift interface: expected %q observed %q", f.Expected, f.Observed)
	}
	if f := vd["switch/sw1/config/vlan_2030"]; f.Expected != "" || !strings.Contains(f.Observed, "name drift") || !f.Open {
		t.Errorf("vlan-drift vlan 30: %+v", f)
	}
	// plc-check: broken.st in the PLC project makes naut check fail on one error; the project-level
	// finding and the diagnostic's finding are open, the tag snapshot and every test stay as they were.
	wantStatus(t, "plc-check", map[string]string{
		"plc/plc1/check": "differs", "plc/plc1/check/broken.st_3a5_3ast_2fcompile": "differs"}, "ok")
	// guest-stopped: historian should run, and does not (it keeps its member, so the spread holds).
	wantStatus(t, "guest-stopped", map[string]string{"incus/hv/state/historian": "differs"}, "ok")
	if f := gapFor(t, "guest-stopped")["incus/hv/state/historian"]; f.Expected != "running" || f.Observed != "stopped" || !f.Open {
		t.Errorf("guest-stopped: %+v", f)
	}
	// guest-colocated: gateway sits on historian's member, which the spread rule forbids.
	wantStatus(t, "guest-colocated", map[string]string{"incus/hv/spread/gateway_2bhistorian": "differs"}, "ok")
	if f := gapFor(t, "guest-colocated")["incus/hv/spread/gateway_2bhistorian"]; f.Observed != "gateway@node1, historian@node1" {
		t.Errorf("guest-colocated: observed %q", f.Observed)
	}
	// node-notready: the worker's Ready condition is False.
	wantStatus(t, "node-notready", map[string]string{"kube/k8s/node/kw1": "differs"}, "ok")
	if f := gapFor(t, "node-notready")["kube/k8s/node/kw1"]; f.Expected != "Ready" || f.Observed != "NotReady" {
		t.Errorf("node-notready: %+v", f)
	}
	wantStatus(t, "failed-test", map[string]string{"bmc/node1/ntp": "differs", "baseline/hw-04/result": "failed"}, "ok")
	wantStatus(t, "stale-capture", nil, "ok") // results have their own age: all fresh
	// stale-capture: every bmc/node1/* finding keeps status ok but is stale, so it is open;
	// node2, node3 and the switches stay fresh.
	for id, f := range gapFor(t, "stale-capture") {
		switch {
		case strings.HasPrefix(id, "bmc/node1/"):
			if f.Freshness != "stale" || !f.Open {
				t.Errorf("stale-capture: %s freshness %s open %v", id, f.Freshness, f.Open)
			}
		case strings.HasPrefix(id, "bmc/"):
			if f.Freshness != "fresh" || f.Open {
				t.Errorf("stale-capture: %s freshness %s open %v", id, f.Freshness, f.Open)
			}
		}
	}
	wantStatus(t, "unsigned-manual", map[string]string{"baseline/site-02/result": "manual"}, "ok")
	// unverified: sw2 is marked, so every switch/sw2/* finding is unverified and none is open.
	uv := map[string]string{}
	for id, f := range gapFor(t, "unverified") {
		if strings.HasPrefix(id, "switch/sw2/") {
			uv[id] = "unverified"
			if f.Open {
				t.Errorf("unverified: %s is open", id)
			}
		}
	}
	if len(uv) == 0 {
		t.Error("unverified: no switch/sw2 findings")
	}
	wantStatus(t, "unverified", uv, "ok")
	// Bad evidence never lets older evidence win: no baseline result is ok.
	got := gapFor(t, "unreadable-run")
	n := 0
	for id, f := range got {
		if strings.HasPrefix(id, "baseline/") && strings.HasSuffix(id, "/result") {
			n++
			if f.Status != "unreadable" {
				t.Errorf("unreadable-run: %s is %s, want unreadable", id, f.Status)
			}
		}
	}
	if n != 10 {
		t.Errorf("unreadable-run: %d result findings, want 10", n)
	}
	// unreadable: node2's newest capture is bad, so every bmc/node2/* finding is unreadable,
	// never ok from the older capture; hw-* results are unaffected.
	wantStatus(t, "unreadable", bmcIDs("node2", "unreadable"), "ok")
	wantStatus(t, "everything", merge(bmcIDs("node3", "unreachable"), uvIDs(t, "everything"), map[string]string{
		"switch/sw1/config/interface_20gigaethernet0_2f3": "differs", "switch/sw1/config/vlan_2030": "differs",
		"plc/plc1/check": "differs", "plc/plc1/check/broken.st_3a5_3ast_2fcompile": "differs",
		"bmc/node2/firmware/bios": "differs", "bmc/node1/ntp": "differs",
		"incus/hv/state/historian": "differs", "kube/k8s/node/kw1": "differs",
		"baseline/hw-01/result": "failed", "baseline/hw-02/result": "failed",
		"baseline/hw-03/result": "failed", "baseline/hw-04/result": "failed",
		"baseline/net-01/result": "failed", "baseline/net-03/result": "failed",
		"baseline/site-02/result": "manual"}), "ok")
	if f := gapFor(t, "stale-capture")["baseline/hw-01/result"]; f.Freshness != "fresh" {
		t.Errorf("stale-capture: results freshness %s", f.Freshness)
	}
}

// Capture level: gap's own capture selection must see the unreadable capture for node2 and
// the unreachable outcome for node3; the BMC check reports them (TestScenarioFindings).
func TestCaptureSelection(t *testing.T) {
	load := func(name string) *gap.Captures {
		at, _ := time.Parse(time.RFC3339, scenario(t, name).At)
		c, err := gap.LoadCaptures(under(run(t, name).files, "captures/"), at)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	c := load("unreadable")
	n2, ok := c.Newest("redfish-inventory/v1", "node2")
	if !ok || n2.Err == nil || !strings.HasSuffix(n2.Dir, "2026-12-12T110000Z") {
		t.Errorf("unreadable: node2 newest = %+v ok=%v, want the corrupt newer capture", n2, ok)
	}
	if n1, ok := c.Newest("redfish-inventory/v1", "node1"); !ok || n1.Err != nil || n1.Outcome != "ok" {
		t.Errorf("unreadable: node1 should be a readable ok capture: %+v", n1)
	}
	c = load("missing-node")
	n3, ok := c.Newest("redfish-inventory/v1", "node3")
	if !ok || n3.Err != nil || n3.Outcome != "unreachable" || n3.Error == "" || len(n3.Files) != 0 {
		t.Errorf("missing-node: node3 newest = %+v ok=%v, want an unreachable capture with an error", n3, ok)
	}
	if n2, ok := c.Newest("redfish-inventory/v1", "node2"); !ok || n2.Outcome != "ok" {
		t.Errorf("missing-node: node2 should stay ok: %+v", n2)
	}
	c = load("stale-capture")
	n1, ok := c.Newest("redfish-inventory/v1", "node1")
	if !ok || n1.TakenAt.Format(time.RFC3339) != "2026-12-03T12:00:00Z" {
		t.Errorf("stale-capture: node1 taken %v", n1.TakenAt)
	}
}

func TestBuildRejectsTypos(t *testing.T) {
	d := load(t)
	base := lab.Scenario{Name: "x", At: "2026-12-12T12:00:00Z", Taken: "2026-12-12T11:00:00Z"}
	for name, f := range map[string]lab.Fault{
		"node typo":    {Name: lab.FaultMissingNode, Target: "node9"},
		"fw typo":      {Name: lab.FaultWrongFirmware, Target: "nod2"},
		"vlan typo":    {Name: lab.FaultVLANDrift, Target: "sw9"},
		"stale typo":   {Name: lab.FaultStaleCapture, Target: "node9"},
		"unread typo":  {Name: lab.FaultUnreadable, Target: ""},
		"name typo":    {Name: "missing-nod", Target: "node3"},
		"run w/target": {Name: lab.FaultUnreadableRun, Target: "node1"},
	} {
		sc := base
		sc.Faults = []lab.Fault{f}
		if _, err := d.Build(sc); err == nil {
			t.Errorf("%s: Build accepted %+v", name, f)
		}
	}
	sc := base
	sc.Sign = []string{"site-99"}
	if _, err := d.Build(sc); err == nil {
		t.Error("Build accepted signing an unknown test")
	}
	sc = base
	sc.Unverified = []string{"sw9"}
	if _, err := d.Build(sc); err == nil {
		t.Error("Build accepted an unknown unverified device")
	}
}

// A capture records the address that was read, and the bmc present check compares it.
func TestCapturesRecordSource(t *testing.T) {
	for _, c := range []struct{ scenario, path, want string }{
		{"baseline", "captures/redfish-inventory/v1/node1/2026-12-12T110000Z/capture.json", "10.99.99.11"},
		{"missing-node", "captures/redfish-inventory/v1/node3/2026-12-12T110000Z/capture.json", "10.99.99.13"},
		{"baseline", "captures/running-config/fsos/v1/sw1/2026-12-12T110000Z/capture.json", "10.99.10.2"},
	} {
		raw := run(t, c.scenario).files[c.path]
		if !strings.Contains(string(raw), `"source": "`+c.want+`"`) {
			t.Errorf("%s/%s: no source %s in %s", c.scenario, c.path, c.want, raw)
		}
	}
}

// The design loads strictly as an argonaut manifest and checks with no errors, and it keeps
// these shapes: two sites, a ring, a cluster with guests and services,
// a UPS, and a PLC with its process types (the UPS and the process types are declared only).
func TestDesignShape(t *testing.T) {
	f, err := os.Open(designDir + "/site.yaml")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	m, err := manifest.Load(f)
	if err != nil {
		t.Fatal(err)
	}
	m.ReadScreens(os.DirFS(designDir))
	for _, x := range manifest.Check(m, nil) {
		if x.Level == manifest.Error {
			t.Errorf("manifest check: %s", x)
		}
	}
	sites := 0
	for _, p := range m.Places {
		if p.Kind == "site" {
			sites++
		}
	}
	kinds := map[string]int{}
	for _, d := range m.Devices {
		kinds[d.Kind]++
	}
	switch {
	case sites < 2:
		t.Errorf("want two sites, got %d", sites)
	case len(m.Rings) == 0 || len(m.Clusters) == 0 || len(m.Guests) < 2 || len(m.Services) == 0:
		t.Errorf("want a ring, a cluster, guests and services: %d %d %d %d", len(m.Rings), len(m.Clusters), len(m.Guests), len(m.Services))
	case kinds["ups"] == 0 || kinds["plc"] == 0 || kinds["switch"] < 3:
		t.Errorf("want a ups, a plc and three switches: %v", kinds)
	case m.Process == nil || len(m.Process.Types) < 2:
		t.Errorf("want motor and analog process types")
	}
}

// The virtual site's BMCs carry only lab serials, so a design of it without one does not load.
// This keeps the virtual site's own designs marked; it protects no real machine.
func TestLabSerialsOnly(t *testing.T) {
	b, err := os.ReadFile(filepath.Join(designDir, "site.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS(designDir)); err != nil {
		t.Fatal(err)
	}
	if bytes.Count(b, []byte("serial: SIM-N2-0001")) != 1 {
		t.Fatal("node2's serial is not in site.yaml exactly once")
	}
	b = bytes.Replace(b, []byte("serial: SIM-N2-0001"), []byte("serial: NOT-LAB-0002"), 1)
	if err := os.WriteFile(filepath.Join(dir, "site.yaml"), b, 0o644); err != nil {
		t.Fatal(err)
	}
	_, err = lab.Load(os.DirFS(dir))
	if err == nil || !strings.Contains(err.Error(), `node2 bmc.serial "NOT-LAB-0002" must be a lab serial (SIM-, then`) {
		t.Errorf("err %v", err)
	}
	for s, want := range map[string]bool{
		"SIM-N1-0001": true, "SIM-1": true, "SIM-N-1": true,
		"SIM-": false, "": false, "sim-N1": false, "NOT-LAB-0001": false, "SIM-n1": false, "SIM--1": false,
		"SIM- ": false, "SIM-\n": false, "SIM-N1 ": false, "SIM-N1\n": false, " SIM-N1": false, "SIM-A B": false,
		"SIM-N1\t": false, "SIM-N1\r\n": false, "SIM-N1/2": false, "SIM-\u00c51": false,
	} {
		if manifest.IsLabSerial(s) != want {
			t.Errorf("IsLabSerial(%q) = %v", s, !want)
		}
	}
}

// A design of the virtual site pins only the virtual site's key for each switch
// (manifest.LabSwitchHostKey): any other key, or none, is refused at load.
func TestLoadRefusesNonLabHostKey(t *testing.T) {
	site, err := os.ReadFile(filepath.Join(designDir, "site.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	pin := manifest.LabSwitchHostKey("sw1")
	for name, repl := range map[string]string{
		"other key": manifest.LabSwitchHostKey("sw2"),
		"no key":    "",
	} {
		t.Run(name, func(t *testing.T) {
			if !strings.Contains(string(site), pin) {
				t.Fatal("site.yaml does not pin sw1's key")
			}
			dir := t.TempDir()
			if err := os.CopyFS(dir, os.DirFS(designDir)); err != nil {
				t.Fatal(err)
			}
			edited := strings.Replace(string(site), pin, repl, 1)
			if err := os.WriteFile(filepath.Join(dir, "site.yaml"), []byte(edited), 0o644); err != nil {
				t.Fatal(err)
			}
			if _, err := lab.Load(os.DirFS(dir)); err == nil || !strings.Contains(err.Error(), "sw1 switch.hostkey") {
				t.Errorf("err %v", err)
			}
		})
	}
}

// ---- the unit's tree and the stand-in's capture of the instance ----

// GitTreeID must be what git itself stores: a folder with a subfolder, a file named like one,
// and an executable file.
func TestGitTreeIDEqualsGit(t *testing.T) {
	m := fstest.MapFS{
		"u/a.txt": {Data: []byte("a\n")}, "u/a/b": {Data: []byte("b\n")}, "u/a.b": {Data: []byte("x\n")},
		"u/run.sh": {Data: []byte("#!/bin/sh\n"), Mode: 0o755},
	}
	id, err := lab.GitTreeID(m, "u")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	git(t, dir, "init", "-q")
	if err := os.MkdirAll(filepath.Join(dir, "u/a"), 0o755); err != nil {
		t.Fatal(err)
	}
	for p, f := range m {
		mode := os.FileMode(0o644)
		if f.Mode != 0 {
			mode = f.Mode
		}
		if err := os.WriteFile(filepath.Join(dir, p), f.Data, mode); err != nil {
			t.Fatal(err)
		}
	}
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "-qm", "x")
	if want := git(t, dir, "rev-parse", "HEAD:u"); id != want {
		t.Errorf("GitTreeID %s, git %s", id, want)
	}
}

// Every rendered capture of the instance carries the tree that git holds for the design's
// unit, and says that it is a stand-in's.
func TestInstanceCapturesCarryTheCommittedTree(t *testing.T) {
	for _, sc := range load(t).Scenarios {
		r := run(t, sc.Name)
		want := git(t, r.design, "rev-parse", "HEAD:./cuttle/units/plc1")
		n := 0
		for p, raw := range r.files {
			if !strings.HasSuffix(p, "/"+lab.InstanceFile) {
				continue
			}
			n++
			var doc struct {
				Units []struct{ Unit, Tree string }
			}
			if json.Unmarshal(raw, &doc) != nil || len(doc.Units) != 1 || doc.Units[0].Tree != want {
				t.Errorf("%s/%s: tree is not the committed %s", sc.Name, p, want)
			}
			if !bytes.Contains(r.files[path.Dir(p)+"/capture.json"], []byte(`"stand_in": true`)) {
				t.Errorf("%s/%s: the capture does not say it is a stand-in", sc.Name, p)
			}
		}
		if n != 1 {
			t.Errorf("%s: %d captures of the instance", sc.Name, n)
		}
	}
}

// The virtual lab site is a lab site; a design with one real device is not.
func TestLabSiteGuard(t *testing.T) {
	d := load(t)
	m, err := manifest.Load(strings.NewReader(mustRead(t, designDir+"/site.yaml")))
	if err != nil {
		t.Fatal(err)
	}
	if !manifest.IsLabSite(m) {
		t.Error("the lab design is not a lab site")
	}
	for _, n := range d.Nodes() {
		m.Devices[n].BMC.Serial = "REAL-1"
		if manifest.IsLabSite(m) {
			t.Error("a real serial still counts as the lab")
		}
		m.Devices[n].BMC.Serial = d.Site.Devices[n].BMC.Serial
		break
	}
	m.Devices["plc1"].PLC.Addr = "192.0.2.5"
	if manifest.IsLabSite(m) {
		t.Error("a PLC outside 10.99.0.0/16 still counts as the lab")
	}
}

func mustRead(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// plc-check opens the naut check findings only: the applied tree is still the design's.
func TestPLCCheckScenarioKeepsAppliedOK(t *testing.T) {
	got := gapFor(t, "plc-check")
	if f := got["plc/plc1/applied"]; f.Status != gap.StatusOK || f.Open {
		t.Errorf("%+v", f)
	}
	if f := got["plc/plc1/check"]; f.Status != gap.StatusDiffers {
		t.Errorf("%+v", f)
	}
}

// Every fault that a scenario injects is one that KnownFault lists.
func TestScenarioFaultsAreKnown(t *testing.T) {
	d := load(t)
	for _, sc := range d.Scenarios {
		for _, f := range sc.Faults {
			if !lab.KnownFault(f.Name) {
				t.Errorf("scenario %s: fault %q is not in KnownFault", sc.Name, f.Name)
			}
		}
	}
}

// healthyIDs are the findings that the report of the healthy site has: one ID for each check that is
// made.
func healthyIDs() map[string]string {
	ids := []string{
		"baseline/hw-01/result", "baseline/hw-02/result", "baseline/hw-03/result", "baseline/hw-04/result",
		"baseline/net-01/result", "baseline/net-02/result", "baseline/net-03/result", "baseline/net-04/result",
		"baseline/site-01/result", "baseline/site-02/result",

		"incus/hv/present", "incus/hv/member/node1", "incus/hv/member/node2", "incus/hv/member/node3",
		"incus/hv/spread/gateway_2bhistorian",
		"incus/hv/state/gateway", "incus/hv/state/historian", "incus/hv/state/kc1", "incus/hv/state/kw1", "incus/hv/state/spare",
		"incus/hv/type/gateway", "incus/hv/type/historian", "incus/hv/type/kc1", "incus/hv/type/kw1", "incus/hv/type/spare",
		"incus/gw1/present", "incus/gw1/state/logger", "incus/gw1/state/web", "incus/gw1/type/logger", "incus/gw1/type/web",
		"incus/gw2/present", "incus/gw2/state/cache", "incus/gw2/type/cache",

		"kube/k8s/present", "kube/k8s/version", "kube/k8s/node/kc1", "kube/k8s/node/kw1",

		"plc/plc1/applied", "plc/plc1/check",

		"switch/sw1/present", "switch/sw1/firmware",
		"switch/sw1/config/hostname_20sw1",
		"switch/sw1/config/vlan_2010", "switch/sw1/config/vlan_2020", "switch/sw1/config/vlan_2099",
		"switch/sw1/config/interface_20vlan_2010",
		"switch/sw1/config/interface_20port-aggregator1",
		"switch/sw1/config/interface_20gigaethernet0_2f1", "switch/sw1/config/interface_20gigaethernet0_2f2",
		"switch/sw1/config/interface_20gigaethernet0_2f3", "switch/sw1/config/interface_20gigaethernet0_2f22",
		"switch/sw1/config/interface_20gigaethernet0_2f23", "switch/sw1/config/interface_20gigaethernet0_2f24",

		"switch/sw2/present", "switch/sw2/firmware",
		"switch/sw2/config/hostname_20sw2",
		"switch/sw2/config/vlan_2010", "switch/sw2/config/vlan_2099",
		"switch/sw2/config/interface_20vlan_2010",
		"switch/sw2/config/interface_20port-aggregator1",
		"switch/sw2/config/interface_20gigaethernet0_2f1", "switch/sw2/config/interface_20gigaethernet0_2f2",
		"switch/sw2/config/interface_20gigaethernet0_2f3", "switch/sw2/config/interface_20gigaethernet0_2f23",
		"switch/sw2/config/interface_20gigaethernet0_2f24",
	}
	out := merge(bmcIDs("node1", ""), bmcIDs("node2", ""), bmcIDs("node3", ""))
	for _, id := range ids {
		out[id] = ""
	}
	return out
}

// The healthy site has exactly the findings of healthyIDs and opens none. Each other scenario has
// those, and what it opens besides them, and opens exactly what its name says. Both lists are
// written by hand, so -update can't change which findings a scenario has or opens. What else a
// finding says is held by the goldens and, for some, by TestScenarioFindings.
func TestOpenFindings(t *testing.T) {
	results := func(status string, ids ...string) map[string]string {
		out := map[string]string{}
		for _, id := range ids {
			out["baseline/"+id+"/result"] = status
		}
		return out
	}
	drift := map[string]string{
		"switch/sw1/config/interface_20gigaethernet0_2f3": "differs", "switch/sw1/config/vlan_2030": "differs"}
	broken := map[string]string{
		"plc/plc1/check": "differs", "plc/plc1/check/broken.st_3a5_3ast_2fcompile": "differs"}
	want := map[string]map[string]string{
		"baseline": {},
		"missing-node": merge(bmcIDs("node3", "unreachable"),
			results("failed", "hw-01", "hw-02", "hw-03", "hw-04")),
		"wrong-firmware": merge(map[string]string{"bmc/node2/firmware/bios": "differs"}, results("failed", "hw-02")),
		"wrong-bios": merge(map[string]string{"bmc/node1/bios/secureboot": "differs", "bmc/node1/power-restore": "differs"},
			results("failed", "hw-03")),
		"vlan-drift":       merge(drift, results("failed", "net-01", "net-03")),
		"plc-check":        broken,
		"guest-stopped":    {"incus/hv/state/historian": "differs"},
		"guest-colocated":  {"incus/hv/spread/gateway_2bhistorian": "differs"},
		"guest-absent":     {"incus/gw1/state/web": "missing", "incus/gw1/type/web": "missing"},
		"guest-wrong-kind": {"incus/gw1/type/logger": "differs"},
		"guest-wrong-host": {"incus/gw1/state/web": "differs", "incus/gw1/type/web": "differs", "incus/gw2/instance/web": "differs"},
		"node-notready":    {"kube/k8s/node/kw1": "differs"},
		"failed-test":      merge(map[string]string{"bmc/node1/ntp": "differs"}, results("failed", "hw-04")),
		// stale evidence is open although what it says is right
		"stale-capture": bmcIDs("node1", "ok"),
		// An unverified switch opens nothing, so reef gap exits 0. The site is still not done
		// (docs/GAP-REPORT.md section 6): tests cover the switch.
		"unverified":      {},
		"unsigned-manual": results("manual", "site-02"),
		"unreadable":      bmcIDs("node2", "unreadable"),
		// the run that can't be read is a finding of its own
		"unreadable-run": merge(results("unreadable", "hw-01", "hw-02", "hw-03", "hw-04", "net-01", "net-02", "net-03",
			"net-04", "site-01", "site-02"), map[string]string{"baseline/results/run/2026-12-12t110000z": "unreadable"}),
		"everything": merge(bmcIDs("node3", "unreachable"), bmcIDs("node1", "ok"), drift, broken, map[string]string{
			"bmc/node1/ntp": "differs", "bmc/node2/firmware/bios": "differs",
			"incus/hv/state/historian": "differs", "kube/k8s/node/kw1": "differs"},
			results("failed", "hw-01", "hw-02", "hw-03", "hw-04", "net-01", "net-03"), results("manual", "site-02")),
	}
	d := load(t)
	if len(want) != len(d.Scenarios) {
		t.Fatalf("%d scenarios in the table, %d declared", len(want), len(d.Scenarios))
	}
	for _, sc := range d.Scenarios {
		w, ok := want[sc.Name]
		if !ok {
			t.Errorf("%s: not in the table", sc.Name)
			continue
		}
		rep := run(t, sc.Name).report
		has := map[string]bool{}
		got := map[string]string{}
		for _, f := range rep.Findings {
			has[f.ID] = true
			if f.Open {
				got[f.ID] = f.Status
			}
		}
		for id := range merge(healthyIDs(), w) {
			if !has[id] {
				t.Errorf("%s: no finding %s", sc.Name, id)
			}
			delete(has, id)
		}
		for id := range has {
			t.Errorf("%s: finding %s is in no list", sc.Name, id)
		}
		if !reflect.DeepEqual(got, w) {
			t.Errorf("%s: open findings %v, want %v", sc.Name, got, w)
		}
		if clean := rep.ExitCode() == 0; clean != (len(w) == 0) {
			t.Errorf("%s: exit code %d", sc.Name, rep.ExitCode())
		}
	}
}
