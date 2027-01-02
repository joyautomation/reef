package lab

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"path"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/joyautomation/reef/internal/yamlfile"
)

// Capture kinds written for the stand-ins (docs/GAP-REPORT.md).
const (
	KindRedfish = "redfish-inventory/v1"
	KindSwitch  = "running-config/fsos/v1"
	Collector   = "lab-stand-in"
	StampLayout = "2006-01-02T150405Z"
)

// UnverifiedReason is the string the unverified overlay writes (argonaut's unverified is a
// string, not a flag).
const UnverifiedReason = "config assumed, not yet seen"

// Fault names. stale-capture, unreadable and unreadable-run change how evidence is collected or
// written; the others change the state of the stand-ins.
const (
	FaultMissingNode    = "missing-node"
	FaultWrongFirmware  = "wrong-firmware"
	FaultWrongBIOS      = "wrong-bios"
	FaultVLANDrift      = "vlan-drift"
	FaultPLCCheck       = "plc-check"
	FaultFailedTest     = "failed-test"
	FaultGuestStopped   = "guest-stopped"
	FaultGuestColocated = "guest-colocated"
	FaultNodeNotReady   = "node-notready"
	FaultGuestAbsent    = "guest-absent"
	FaultGuestWrongKind = "guest-wrong-kind"
	FaultGuestWrongHost = "guest-wrong-host"
	FaultStaleCapture   = "stale-capture"
	FaultUnreadable     = "unreadable"
	FaultUnreadableRun  = "unreadable-run"
	staleAge            = 9 * 24 * time.Hour
	wrongBIOSVersion    = "9.2"
	wrongSecureBoot     = "Disabled"
	wrongPowerRestore   = "AlwaysOff"
	driftPort           = "GigaEthernet0/3"
	driftVLAN           = 30
	signer              = "lab-user"
	unreachableErrorFmt = "dial tcp %s:443: connect: connection refused"
)

// KnownFault is whether Apply knows the fault name.
func KnownFault(name string) bool {
	switch name {
	case FaultMissingNode, FaultWrongFirmware, FaultWrongBIOS, FaultVLANDrift, FaultPLCCheck,
		FaultFailedTest, FaultStaleCapture, FaultUnreadable, FaultUnreadableRun,
		FaultGuestStopped, FaultGuestColocated, FaultNodeNotReady,
		FaultGuestAbsent, FaultGuestWrongKind, FaultGuestWrongHost:
		return true
	}
	return false
}

// Apply changes the stand-in state for a state fault. Other faults are ignored here.
func (d *Design) Apply(st *State, f Fault) error {
	switch f.Name {
	case FaultMissingNode:
		n, err := node(st, f)
		if err != nil {
			return err
		}
		n.Down = true
	case FaultWrongFirmware:
		n, err := node(st, f)
		if err != nil {
			return err
		}
		n.BIOSVer = wrongBIOSVersion
	case FaultWrongBIOS:
		// Two settings: a BIOS attribute and the power-restore policy.
		n, err := node(st, f)
		if err != nil {
			return err
		}
		for _, k := range []string{"SecureBoot", "PowerRestorePolicy"} {
			if _, ok := n.Bios[k]; !ok {
				return fmt.Errorf("fault %s: node %s has no BIOS attribute %s in the design", f.Name, f.Target, k)
			}
		}
		n.Bios["SecureBoot"] = wrongSecureBoot
		n.Bios["PowerRestorePolicy"] = wrongPowerRestore
	case FaultFailedTest:
		n, err := node(st, f)
		if err != nil {
			return err
		}
		n.NTP = nil
	case FaultVLANDrift:
		s, ok := st.Switches[f.Target]
		if !ok {
			return fmt.Errorf("fault %s: no switch %q", f.Name, f.Target)
		}
		p, ok := s.Ports[driftPort]
		if !ok {
			return fmt.Errorf("fault %s: %s has no port %s", f.Name, f.Target, driftPort)
		}
		p.VLAN = 10
		s.Ports[driftPort] = p
		s.VLANs[driftVLAN] = "drift"
	case FaultPLCCheck:
		if dev := d.Site.Devices[f.Target]; dev.PLC == nil || dev.PLC.Cuttle.Unit == "" {
			return fmt.Errorf("fault %s: %q is not a PLC with a project", f.Name, f.Target)
		}
		st.PLCBroken[f.Target] = true
	case FaultGuestStopped:
		g, ok := st.Guests[f.Target]
		if !ok {
			return fmt.Errorf("fault %s: no guest %q in a checked incus cluster", f.Name, f.Target)
		}
		g.Status = "Stopped"
	case FaultGuestColocated:
		g, ok := st.Guests[f.Target]
		if !ok {
			return fmt.Errorf("fault %s: no guest %q in a checked incus cluster", f.Name, f.Target)
		}
		for _, e := range d.Site.Expectations {
			named := false
			for _, m := range e.Members {
				named = named || m == f.Target
			}
			if !named || e.Spread != "hosts" {
				continue
			}
			for _, m := range e.Members {
				if o, ok := st.Guests[m]; ok && m != f.Target {
					g.Location = o.Location
					return nil
				}
			}
		}
		return fmt.Errorf("fault %s: no spread expectation keeps %q apart from another guest", f.Name, f.Target)
	case FaultGuestAbsent, FaultGuestWrongKind, FaultGuestWrongHost:
		g, ok := st.Guests[f.Target]
		if !ok {
			return fmt.Errorf("fault %s: no guest %q in a checked incus cluster or host", f.Name, f.Target)
		}
		switch f.Name {
		case FaultGuestAbsent:
			g.Absent = true
		case FaultGuestWrongKind:
			if d.Site.Guests[f.Target].Kind == "container" {
				g.Type = "virtual-machine"
			} else {
				g.Type = "container"
			}
		case FaultGuestWrongHost:
			// the guest is on another standalone host than the design says
			in := d.Site.Guests[f.Target].In
			if _, standalone := d.Site.Devices[in]; !standalone || d.Site.Devices[in].Incus == nil {
				return fmt.Errorf("fault %s: %q is not a guest of a standalone incus host", f.Name, f.Target)
			}
			for _, h := range d.IncusHosts() {
				if h != in {
					g.Host = h
					return nil
				}
			}
			return fmt.Errorf("fault %s: there is no second standalone host", f.Name)
		}
	case FaultNodeNotReady:
		for _, cid := range d.KubeClusters() {
			if n, ok := st.KubeNodes[cid][f.Target]; ok {
				n.Ready = "False"
				return nil
			}
		}
		return fmt.Errorf("fault %s: no node %q in a checked kubernetes cluster", f.Name, f.Target)
	case FaultStaleCapture, FaultUnreadable:
		if _, ok := st.Nodes[f.Target]; !ok {
			if _, ok := st.Switches[f.Target]; !ok && d.Site.Devices[f.Target].PLC == nil {
				return fmt.Errorf("fault %s: no target %q", f.Name, f.Target)
			}
		}
	case FaultUnreadableRun:
		if f.Target != "" {
			return fmt.Errorf("fault %s takes no target, got %q", f.Name, f.Target)
		}
	default:
		return fmt.Errorf("unknown fault %q", f.Name)
	}
	return nil
}

func node(st *State, f Fault) (*NodeState, error) {
	n, ok := st.Nodes[f.Target]
	if !ok {
		return nil, fmt.Errorf("fault %s: no node %q", f.Name, f.Target)
	}
	return n, nil
}

// Read is what a collector gets from one target.
type Read struct {
	Kind    string
	Outcome string
	Error   string
	// Source is the address the collector reached (for a stand-in, the design's address).
	Source string
	// StandIn marks a read that came from a stand-in, not from the real system (the capture
	// envelope records it as "stand_in": true; the gap report counts it as a pass only on the
	// virtual lab site).
	StandIn bool
	// Collector names what made the read; empty means the lab's stand-in (the Collector constant).
	Collector string
	Files     map[string][]byte
}

// ReadTarget reads a node's BMC or a switch from the stand-in state.
func (d *Design) ReadTarget(st *State, target string) (Read, error) {
	if n, ok := st.Nodes[target]; ok {
		if n.Down {
			return Read{Kind: KindRedfish, Outcome: "unreachable", Source: d.Site.Devices[target].BMC.Addr,
				Error: fmt.Sprintf(unreachableErrorFmt, d.Site.Devices[target].BMC.Addr)}, nil
		}
		return Read{Kind: KindRedfish, Outcome: "ok", Source: d.Site.Devices[target].BMC.Addr, Files: RenderBMC(target, n)}, nil
	}
	if s, ok := st.Switches[target]; ok {
		files, err := d.RenderSwitch(target, s)
		if err != nil {
			return Read{}, err
		}
		return Read{Kind: KindSwitch, Outcome: "ok", Source: d.Site.Devices[target].Switch.Mgmt, Files: files}, nil
	}
	if dev, ok := d.Site.Devices[target]; ok && dev.PLC != nil {
		files, err := d.RenderPLC(target)
		if err != nil {
			return Read{}, err
		}
		return Read{Kind: KindPLC, Outcome: "ok", Source: dev.PLC.Addr, Files: files}, nil
	}
	return Read{}, fmt.Errorf("no such target %q", target)
}

// ReadNautCheck reads `naut check --json` of a PLC's project from the stand-in state.
func (d *Design) ReadNautCheck(st *State, target string) (Read, error) {
	files, err := d.RenderNautCheck(target, st.PLCBroken[target])
	if err != nil {
		return Read{}, err
	}
	return Read{Kind: KindNautCheck, Outcome: "ok", Source: d.Site.Devices[target].PLC.Addr, Files: files}, nil
}

// Stamp formats a capture folder name.
func Stamp(t time.Time) string { return t.UTC().Format(StampLayout) }

// WriteCapture adds the capture folder for a read to files (paths relative to the captures
// root) and returns the folder.
func WriteCapture(files map[string][]byte, target string, r Read, taken time.Time) string {
	dir := path.Join(r.Kind, target, Stamp(taken))
	names := make([]string, 0, len(r.Files))
	for n, b := range r.Files {
		names = append(names, n)
		files[path.Join(dir, n)] = b
	}
	sort.Strings(names)
	files[path.Join(dir, "capture.json")] = captureJSON(r.Kind, target, r.Source, taken, r.Outcome, r.Error, names, r.StandIn, r.Collector)
	return dir
}

func captureJSON(kind, target, source string, taken time.Time, outcome, errText string, names []string, standIn bool, collector string) []byte {
	if collector == "" {
		collector = Collector
	}
	if names == nil {
		names = []string{}
	}
	return jsonFile(struct {
		Kind      string   `json:"kind"`
		Version   string   `json:"version"`
		Collector string   `json:"collector"`
		Target    string   `json:"target"`
		Source    string   `json:"source"`
		TakenAt   string   `json:"taken_at"`
		Outcome   string   `json:"outcome"`
		Error     string   `json:"error"`
		Files     []string `json:"files"`
		StandIn   bool     `json:"stand_in,omitempty"`
	}{kind, "1", collector, target, source, taken.UTC().Format(time.RFC3339), outcome, errText, names, standIn})
}

// ---- probes ----

type probeResult struct {
	Pass   bool
	Detail string
}

// Probe runs one auto test against the stand-in state. It parses the same files a collector
// reads, and compares them with the design.
func (d *Design) Probe(id string, st *State, covers []string) probeResult {
	return d.ProbeWith(id, func(t string) (Read, error) { return d.ReadTarget(st, t) }, covers)
}

// Reader reads one target.
type Reader func(target string) (Read, error)

// ProbeWith is Probe over any Reader.
func (d *Design) ProbeWith(id string, rd Reader, covers []string) probeResult {
	fail := func(f string, a ...any) probeResult { return probeResult{false, fmt.Sprintf(f, a...)} }
	ok := probeResult{true, ""}
	switch id {
	case "hw-01", "hw-02", "hw-03", "hw-04":
		for _, n := range covers {
			r, err := rd(n)
			if err != nil {
				return fail("%v", err)
			}
			if r.Outcome != "ok" {
				return fail("%s: %s", n, r.Outcome)
			}
			want := d.Site.Devices[n].BMC
			switch id {
			case "hw-01":
				var v struct{ SerialNumber string }
				if json.Unmarshal(r.Files["Systems-1.json"], &v) != nil || v.SerialNumber != want.Serial {
					return fail("%s: serial %q, want %q", n, v.SerialNumber, want.Serial)
				}
			case "hw-02":
				var v struct {
					Members []struct{ Id, Version string }
				}
				_ = json.Unmarshal(r.Files["FirmwareInventory.json"], &v)
				got := map[string]string{}
				for _, m := range v.Members {
					got[m.Id] = m.Version
				}
				if got["BIOS"] != want.Firmware.BIOS || got["BMC"] != want.Firmware.BMC {
					return fail("%s: firmware bios %q bmc %q", n, got["BIOS"], got["BMC"])
				}
			case "hw-03":
				var v struct{ Attributes map[string]string }
				_ = json.Unmarshal(r.Files["Bios.json"], &v)
				for k, w := range want.BIOS {
					if v.Attributes[k] != w {
						return fail("%s: bios %s is %q, want %q", n, k, v.Attributes[k], w)
					}
				}
			case "hw-04":
				var v struct{ NTP struct{ NTPServers []string } }
				_ = json.Unmarshal(r.Files["Managers-1.json"], &v)
				if !sameSet(v.NTP.NTPServers, want.NTP) {
					return fail("%s: ntp %v, want %v", n, v.NTP.NTPServers, want.NTP)
				}
			}
		}
		return ok
	case "net-01", "net-02":
		for _, s := range covers {
			r, err := rd(s)
			if err != nil {
				return fail("%v", err)
			}
			if r.Outcome != "ok" {
				return fail("%s: %s", s, r.Outcome)
			}
			base, err := d.RenderSwitch(s, d.Baseline().Switches[s])
			if err != nil {
				return fail("%v", err)
			}
			if !sameSet(lines(string(r.Files["running-config.txt"])), lines(string(base["running-config.txt"]))) {
				return fail("%s: running config differs from intent", s)
			}
		}
		return ok
	case "net-03":
		for _, s := range covers {
			r, err := rd(s)
			if err != nil {
				return fail("%v", err)
			}
			if r.Outcome != "ok" {
				return fail("%s: %s", s, r.Outcome)
			}
			var got []string
			for _, l := range lines(string(r.Files["vlan.txt"]))[1:] {
				got = append(got, strings.Fields(l)[0])
			}
			var want []string
			for id := range d.Site.Devices[s].Switch.VLANs {
				want = append(want, itoa(id))
			}
			sort.Strings(got)
			sort.Strings(want)
			if !sameSet(got, want) {
				return fail("%s: vlans %v, want %v", s, got, want)
			}
		}
		return ok
	case "net-04":
		for _, s := range covers {
			r, err := rd(s)
			if err != nil {
				return fail("%v", err)
			}
			if r.Outcome != "ok" {
				return fail("%s: %s", s, r.Outcome)
			}
			carried := map[string]bool{}
			for _, l := range lines(string(r.Files["running-config.txt"])) {
				if rest, found := strings.CutPrefix(l, "switchport trunk allowed vlan "); found {
					for _, v := range strings.Split(rest, ",") {
						carried[v] = true
					}
				}
			}
			if !carried["10"] || !carried["99"] {
				return fail("%s: trunk does not carry vlans 10 and 99", s)
			}
		}
		return ok
	}
	return fail("no probe for %s", id)
}

func lines(s string) []string {
	var out []string
	for _, l := range strings.Split(s, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			out = append(out, l)
		}
	}
	return out
}

func sameSet(a, b []string) bool {
	m := map[string]bool{}
	for _, x := range a {
		m[x] = true
	}
	n := map[string]bool{}
	for _, x := range b {
		n[x] = true
	}
	if len(m) != len(n) {
		return false
	}
	for x := range m {
		if !n[x] {
			return false
		}
	}
	return true
}

// ---- results ----

// resultEntry is one results.json entry (docs/GAP-REPORT.md section 2).
type resultEntry struct {
	ID       string   `json:"id"`
	Status   string   `json:"status"`
	At       string   `json:"at"`
	By       string   `json:"by"`
	Detail   string   `json:"detail"`
	Evidence []string `json:"evidence"`
}

func resultsJSON(runAt time.Time, site string, rs []resultEntry) []byte {
	if rs == nil {
		rs = []resultEntry{}
	}
	return jsonFile(struct {
		Run     string        `json:"run"`
		Site    string        `json:"site"`
		Results []resultEntry `json:"results"`
	}{"run-" + Stamp(runAt), site, rs})
}

// TestRun runs every auto test against st and returns the results.json bytes. Manual tests
// named in sign get a result signed by lab-user; other manual tests get none. evidence maps
// a node or switch to the capture folder the run's captures used.
func (d *Design) TestRun(st *State, at time.Time, sign []string, evidence map[string]string) ([]byte, error) {
	return d.TestRunWith(func(t string) (Read, error) { return d.ReadTarget(st, t) }, at, sign, evidence)
}

// TestRunWith is TestRun over any Reader.
func (d *Design) TestRunWith(rd Reader, at time.Time, sign []string, evidence map[string]string) ([]byte, error) {
	var rs []resultEntry
	signed := map[string]bool{}
	for _, s := range sign {
		signed[s] = true
	}
	covers, err := d.covers()
	if err != nil {
		return nil, err
	}
	for _, t := range d.Tests {
		e := resultEntry{ID: t.ID, At: at.UTC().Format(time.RFC3339), Evidence: []string{}}
		switch t.Mode {
		case "auto":
			p := d.ProbeWith(t.ID, rd, covers[t.ID])
			e.Status, e.Detail = "PASS", ""
			if !p.Pass {
				e.Status, e.Detail = "FAIL", p.Detail
			}
			for _, c := range covers[t.ID] {
				if dir, ok := evidence[c]; ok {
					e.Evidence = append(e.Evidence, path.Join(dir, "capture.json"))
				}
			}
		case "manual":
			if !signed[t.ID] {
				continue
			}
			e.Status, e.By = "PASS", signer
		}
		rs = append(rs, e)
	}
	return resultsJSON(at, d.Site.Site.ID, rs), nil
}

// covers reads tests.yaml's covers lists (kept out of TestDef so the type stays small).
func (d *Design) covers() (map[string][]string, error) {
	var tf struct {
		Tests []struct {
			ID     string   `yaml:"id"`
			Covers []string `yaml:"covers"`
		} `yaml:"tests"`
	}
	if err := readYAML(d.FS, "tests.yaml", &tf); err != nil {
		return nil, err
	}
	out := map[string][]string{}
	for _, t := range tf.Tests {
		out[t.ID] = t.Covers
	}
	return out, nil
}

// ---- scenarios ----

// Files is a tree of file paths (slash-separated, relative) to contents.
type Files map[string][]byte

// Build renders one scenario into a file tree: captures/, results/, at, and design/ when the
// scenario overlays the design. Same inputs, same bytes.
func (d *Design) Build(sc Scenario) (Files, error) {
	at, err := time.Parse(time.RFC3339, sc.At)
	if err != nil {
		return nil, fmt.Errorf("scenario %s: at: %w", sc.Name, err)
	}
	taken, err := time.Parse(time.RFC3339, sc.Taken)
	if err != nil {
		return nil, fmt.Errorf("scenario %s: taken: %w", sc.Name, err)
	}
	known := map[string]bool{}
	for _, t := range d.Tests {
		known[t.ID] = true
	}
	for _, id := range sc.Sign {
		if !known[id] {
			return nil, fmt.Errorf("scenario %s: sign: no test %q", sc.Name, id)
		}
	}
	st := d.Baseline()
	collectAt := map[string]time.Time{}
	var corruptNode string
	corruptRun := false
	for _, f := range sc.Faults {
		if err := d.Apply(st, f); err != nil {
			return nil, fmt.Errorf("scenario %s: %w", sc.Name, err)
		}
		switch f.Name {
		case FaultStaleCapture:
			collectAt[f.Target] = at.Add(-staleAge)
		case FaultUnreadable:
			corruptNode = f.Target
		case FaultUnreadableRun:
			corruptRun = true
		}
	}
	out := Files{}
	caps := Files{}
	evidence := map[string]string{}
	targets := append(append(d.Nodes(), d.Switches()...), d.PLCs()...)
	for _, t := range targets {
		r, err := d.ReadTarget(st, t)
		if err != nil {
			return nil, err
		}
		when := taken
		if w, ok := collectAt[t]; ok {
			when = w
		}
		if t == corruptNode {
			// An older good capture, then a newer one whose capture.json cannot be parsed.
			good, err := d.ReadTarget(d.Baseline(), t)
			if err != nil {
				return nil, err
			}
			WriteCapture(caps, t, good, taken.Add(-24*time.Hour))
			caps[path.Join(r.Kind, t, Stamp(taken), "capture.json")] = []byte("{not json\n")
			evidence[t] = path.Join(r.Kind, t, Stamp(taken))
			continue
		}
		evidence[t] = WriteCapture(caps, t, r, when)
	}
	for _, t := range d.PLCs() {
		if d.Site.Devices[t].PLC.Cuttle.Unit == "" {
			continue
		}
		r, err := d.ReadNautCheck(st, t)
		if err != nil {
			return nil, err
		}
		when := taken
		if w, ok := collectAt[t]; ok {
			when = w
		}
		WriteCapture(caps, d.Site.Devices[t].PLC.Cuttle.Unit, r, when)
	}
	for _, inst := range d.Instances() {
		r, err := d.ReadInstance(inst, taken)
		if err != nil {
			return nil, err
		}
		when := taken
		if w, ok := collectAt[inst]; ok {
			when = w
		}
		WriteCapture(caps, inst, r, when)
	}
	for _, c := range d.IncusClusters() {
		r, err := d.ReadIncusInventory(st, c)
		if err != nil {
			return nil, err
		}
		WriteCapture(caps, c, r, taken)
	}
	for _, h := range d.IncusHosts() {
		r, err := d.ReadIncusHostInventory(st, h)
		if err != nil {
			return nil, err
		}
		WriteCapture(caps, h, r, taken)
	}
	for _, c := range d.KubeClusters() {
		r, err := d.ReadKubeInventory(st, c)
		if err != nil {
			return nil, err
		}
		WriteCapture(caps, c, r, taken)
	}
	for p, b := range caps {
		out["captures/"+p] = b
	}
	runBytes, err := d.TestRun(st, taken, sc.Sign, evidence)
	if err != nil {
		return nil, err
	}
	if corruptRun {
		old, err := d.TestRun(d.Baseline(), taken.Add(-24*time.Hour), []string{"site-01", "site-02"}, nil)
		if err != nil {
			return nil, err
		}
		out["results/"+Stamp(taken.Add(-24*time.Hour))+"/results.json"] = old
		runBytes = []byte("{\"run\": \n")
	}
	out["results/"+Stamp(taken)+"/results.json"] = runBytes
	out["at"] = []byte(at.UTC().Format(time.RFC3339) + "\n")
	if len(sc.Unverified) > 0 {
		des, err := d.overlay(sc.Unverified)
		if err != nil {
			return nil, err
		}
		for p, b := range des {
			out["design/"+p] = b
		}
	}
	return out, nil
}

// overlay copies the design and marks devices unverified in site.yaml.
func (d *Design) overlay(names []string) (Files, error) {
	files := Files{}
	err := fs.WalkDir(d.FS, ".", func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if systemIgnored(e.Name(), e.IsDir()) {
			if e.IsDir() {
				return fs.SkipDir
			}
			return nil // what naut writes while it runs; the system repo's .gitignore drops it
		}
		if e.IsDir() {
			return nil
		}
		if p == "scenarios.yaml" {
			return nil // the overlay is the design the report judges, not the generator's input
		}
		b, err := fs.ReadFile(d.FS, p)
		files[p] = b
		return err
	})
	if err != nil {
		return nil, err
	}
	var doc yaml.Node
	if err := yamlfile.Unmarshal(files["site.yaml"], &doc); err != nil {
		return nil, err
	}
	devices := mapValue(doc.Content[0], "devices")
	for _, n := range names {
		dev := mapValue(devices, n)
		if dev == nil {
			return nil, fmt.Errorf("overlay: no device %q", n)
		}
		dev.Content = append(dev.Content,
			&yaml.Node{Kind: yaml.ScalarNode, Value: "unverified"},
			&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: UnverifiedReason})
	}
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(&doc); err != nil {
		return nil, err
	}
	files["site.yaml"] = buf.Bytes()
	return files, nil
}

func mapValue(m *yaml.Node, key string) *yaml.Node {
	if m == nil {
		return nil
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i+1]
		}
	}
	return nil
}
