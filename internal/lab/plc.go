package lab

import (
	"fmt"
	"io/fs"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/joyautomation/reef/internal/yamlfile"
)

// KindPLC is the capture kind of a nautilus PLC's tag snapshot (docs/GAP-REPORT.md).
// tags.json is {"tags": {name: {member: value}}}: what the PLC's tag API reports, cut down to
// the tags the design declares.
const KindPLC = "plc-tags/v1"

// PLCTagsFile is the one file of a plc-tags capture.
const PLCTagsFile = "tags.json"

// PLCMembers returns the members of a process type and whether each is a bit (else a number),
// from the roles, faults and limit alarms the site declares for it.
func (d *Design) PLCMembers(typ string) (map[string]bool, error) {
	t, ok := d.Site.Process.Types[typ]
	if !ok {
		return nil, fmt.Errorf("no process type %q", typ)
	}
	out := map[string]bool{}
	for _, m := range t.Roles {
		out[m] = t.Kind != "analog"
	}
	if f := t.Faults; f.Kind == 4 { // a mapping node: member, text, member, text...
		for i := 0; i+1 < len(f.Content); i += 2 {
			out[f.Content[i].Value] = true
		}
	}
	for _, l := range t.Limits {
		out[l.Alarm] = true
	}
	return out, nil
}

// RenderPLC renders the PLC's tag snapshot at rest: every declared tag with every member of
// its type, bits false and numbers zero, except an analog's range, which is its declared scale.
// A running PLC reports values; the members are what a check can hold it to.
func (d *Design) RenderPLC(name string) (map[string][]byte, error) {
	p := d.Site.Devices[name].PLC
	if p == nil {
		return nil, fmt.Errorf("%s has no plc", name)
	}
	ptags, err := d.PLCTags(name)
	if err != nil {
		return nil, err
	}
	tags := obj{}
	ids := make([]string, 0, len(ptags))
	for id := range ptags {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		tg := ptags[id]
		members, err := d.PLCMembers(tg.Type)
		if err != nil {
			return nil, fmt.Errorf("%s tag %s: %w", name, id, err)
		}
		v := obj{}
		for m, bit := range members {
			if bit {
				v[m] = false
			} else {
				v[m] = 0.0
			}
		}
		t := d.Site.Process.Types[tg.Type]
		if len(tg.Scale) == 2 && t.Kind == "analog" {
			v[t.Roles["low-scale"]], v[t.Roles["high-scale"]] = tg.Scale[0], tg.Scale[1]
		}
		tags[id] = v
	}
	return map[string][]byte{PLCTagsFile: jsonFile(obj{"tags": tags})}, nil
}

// PLCTags reads the tags of a PLC from its unit's nautilus.yaml: every state tag that has a
// process type, with an analog's range from its init LowScale and HighScale. The design
// declares none: the unit is the only source.
func (d *Design) PLCTags(name string) (map[string]PLCTag, error) {
	p := d.Site.Devices[name].PLC
	if p == nil {
		return nil, fmt.Errorf("%s has no plc", name)
	}
	raw, err := fs.ReadFile(d.FS, p.UnitDir()+"/nautilus.yaml")
	if err != nil {
		return nil, err
	}
	var doc struct {
		Tags []struct {
			Name string    `yaml:"name"`
			Role string    `yaml:"role"`
			Type string    `yaml:"type"`
			Init yaml.Node `yaml:"init"`
		} `yaml:"tags"`
	}
	if err := yamlfile.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("%s/nautilus.yaml: %w", p.UnitDir(), err)
	}
	out := map[string]PLCTag{}
	for _, t := range doc.Tags {
		if t.Role != "state" || t.Type == "" {
			continue
		}
		tg := PLCTag{Type: t.Type}
		var init struct {
			Low  *float64 `yaml:"LowScale"`
			High *float64 `yaml:"HighScale"`
		}
		if t.Init.Kind == yaml.MappingNode {
			if err := t.Init.Decode(&init); err != nil {
				return nil, fmt.Errorf("%s/nautilus.yaml: tag %s init: %w", p.UnitDir(), t.Name, err)
			}
		}
		if init.Low != nil && init.High != nil {
			tg.Scale = []float64{*init.Low, *init.High}
		}
		out[t.Name] = tg
	}
	return out, nil
}

// KindNautCheck is the capture kind of `naut check --json` on a PLC's project (the gap layer
// "plc"). Its files are naut's stdout, byte for byte, and its exit code.
const (
	KindNautCheck = "naut-check/v1"
	NautCheckFile = "check.json"
	ExitCodeFile  = "exit-code.txt"
	// BrokenFile is the stray source the plc-check fault writes into the PLC project; naut check
	// reads every .st file of the project, the running PLC reads only the programs of its tasks.
	BrokenFile = "broken.st"
	// BrokenST has one compile error, at line 5 column 6.
	BrokenST = "PROGRAM broken\nVAR\n  a : BOOL;\nEND_VAR\na := y;\nEND_PROGRAM\n"
)

// RenderNautCheck renders what `naut check --json` prints for the PLC's unit: clean, or with
// the one error the plc-check fault causes. The shape is nautilus' machine-output contract
// (schema 1); the file count is the project's .st files.
func (d *Design) RenderNautCheck(name string, broken bool) (map[string][]byte, error) {
	p := d.Site.Devices[name].PLC
	if p == nil || p.Cuttle.Unit == "" {
		return nil, fmt.Errorf("%s has no plc unit", name)
	}
	ents, err := fs.ReadDir(d.FS, p.UnitDir())
	if err != nil {
		return nil, err
	}
	files := 0
	for _, e := range ents {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".st") {
			files++
		}
	}
	diags := []obj{}
	exit := "0\n"
	if broken {
		files++
		exit = "1\n"
		diags = append(diags, obj{"file": BrokenFile, "line": 5, "col": 6, "severity": "error", "id": "st/compile",
			"message": "undeclared identifier \"y\" (declare in VAR_* or VAR_GLOBAL block)"})
	}
	errs := len(diags)
	doc := obj{"schema": 1, "target": "", "files": files, "errors": errs, "warnings": 0, "infos": 0, "diagnostics": diags}
	return map[string][]byte{NautCheckFile: jsonFile(doc), ExitCodeFile: []byte(exit)}, nil
}
