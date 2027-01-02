// Package lab is the virtual site: a small plant that is entirely invented, and the renderer of what
// collectors would read of it. The design is testdata/lab-site; each entry of its scenarios.yaml is
// one way for the plant to be as designed or wrong. testdata/baseline/gap.json is the report that
// `reef gap` must make of the healthy one, and testdata/<scenario>/from-baseline.json what another
// scenario's report has different (go test ./internal/lab -update writes those; read the diff).
//
// It renders Redfish JSON per BMC, running-config text per switch and the other captures and test
// results, straight from the design. It opens no socket and reads no clock or environment: callers
// pass the design as an fs.FS and every time as an argument.
//
// Nothing here is a real read. Every readable capture names the collector "lab-stand-in". Those of
// the instance, Incus and Kubernetes also say "stand_in": true, so the gap report counts them only
// on the virtual lab site; the Redfish, switch, PLC tag and naut check captures do not say it.
//
// The virtual site is known by its marks (internal/manifest/lab.go): addresses in 10.99.0.0/16,
// BMC serials that start SIM-, and for each switch the host key manifest.LabSwitchHostKey. Anybody
// can work out the private half of that key from the source. It only marks a design as the virtual
// site, and no real switch may use it.
package lab

import (
	"fmt"
	"io/fs"
	"net/netip"
	"sort"
	"strconv"

	"gopkg.in/yaml.v3"

	"github.com/joyautomation/reef/internal/manifest"
	"github.com/joyautomation/reef/internal/yamlfile"
)

// Site is the part of site.yaml the lab needs.
type Site struct {
	Site struct {
		ID string `yaml:"id"`
	} `yaml:"site"`
	Devices map[string]Device `yaml:"devices"`
	// Clusters and Guests are read for the incus and kube stand-ins (inventory.go).
	Clusters map[string]Cluster `yaml:"clusters"`
	Guests   map[string]Guest   `yaml:"guests"`
	// Expectations are read for guest-colocated: the guests a spread rule keeps apart.
	Expectations []struct {
		Members []string `yaml:"members"`
		Spread  string   `yaml:"spread"`
	} `yaml:"expectations"`
	Process struct {
		Types map[string]ProcessType `yaml:"types"`
	} `yaml:"process"`
}

// Cluster is the part of a cluster the inventory stand-ins render.
type Cluster struct {
	Kind           string   `yaml:"kind"`
	Members        []string `yaml:"members"`
	GuestPlacement *struct {
		GuestLabel string `yaml:"guest-label"`
	} `yaml:"guest-placement"`
	Incus *struct {
		Project string `yaml:"project"`
	} `yaml:"incus"`
	Nodes map[string][]string `yaml:"nodes"`
	API   *struct {
		VIP  string `yaml:"vip"`
		Port int    `yaml:"port"`
	} `yaml:"api"`
	Kube *struct {
		Context string `yaml:"context"`
		Version string `yaml:"version"`
	} `yaml:"kube"`
}

// Guest is the part of a guest the incus stand-in renders.
type Guest struct {
	Kind   string            `yaml:"kind"`
	In     string            `yaml:"in"`
	Match  map[string]string `yaml:"match"`
	Expect string            `yaml:"expect"`
	Prefer string            `yaml:"prefer"`
}

// ProcessType is the part of a process type the PLC render needs: which members the type has,
// and of what kind (a motor's are all bits; an analog's roles are numbers, its limit alarms bits).
type ProcessType struct {
	Kind   string            `yaml:"kind"`
	Roles  map[string]string `yaml:"roles"`
	Faults yaml.Node         `yaml:"faults"` // member: text, in the site's order
	Limits []struct {
		Alarm string `yaml:"alarm"`
	} `yaml:"limits"`
}

// Device is one entry of site.yaml devices.
type Device struct {
	Kind       string  `yaml:"kind"`
	Unverified string  `yaml:"unverified"`
	BMC        *BMC    `yaml:"bmc"`
	Switch     *Switch `yaml:"switch"`
	PLC        *PLC    `yaml:"plc"`
	Incus      *struct {
		Project string `yaml:"project"`
	} `yaml:"incus"`
}

// PLC is what the design expects of a nautilus PLC: where its tag API is, and the unit (a folder of
// the design's cuttle/units/) that holds its project. Tags come from the unit.
type PLC struct {
	Addr   string `yaml:"addr"`
	Cuttle struct {
		Instance string `yaml:"instance"`
		Unit     string `yaml:"unit"`
	} `yaml:"cuttle"`
	Logix bool `yaml:"logix"`
}

// PLCTag is one tag of the PLC, read from the unit's nautilus.yaml. Scale is [low, high] for
// an analog.
type PLCTag struct {
	Type  string
	Scale []float64
}

// UnitDir is the unit's folder in the design.
func (p *PLC) UnitDir() string { return manifest.FormatArgonaut.UnitDir(p.Cuttle.Unit) }

// BMC is what the design expects of a server's BMC.
type BMC struct {
	Addr     string `yaml:"addr"`
	Serial   string `yaml:"serial"`
	Firmware struct {
		BIOS string `yaml:"bios"`
		BMC  string `yaml:"bmc"`
	} `yaml:"firmware"`
	BIOS map[string]string `yaml:"bios"`
	// PowerRestore is rendered as the BIOS attribute PowerRestorePolicy, which the bmc check reads.
	PowerRestore string   `yaml:"power-restore"`
	NTP          []string `yaml:"ntp"`
}

// Switch is the intent for one switch.
type Switch struct {
	OS       string          `yaml:"os"`
	Mgmt     string          `yaml:"mgmt"`
	HostKey  string          `yaml:"hostkey"`
	Firmware string          `yaml:"firmware"`
	VLANs    map[int]string  `yaml:"vlans"`
	Ports    map[string]Port `yaml:"ports"`
	Config   string          `yaml:"config"`
}

// Port is one switch port.
type Port struct {
	Mode  string `yaml:"mode"`
	VLAN  int    `yaml:"vlan"`
	VLANs []int  `yaml:"vlans"`
}

// Design is the loaded design folder: the site, the baseline tests and the switch templates.
type Design struct {
	Site      Site
	Tests     []TestDef
	Scenarios []Scenario
	Templates map[string]string // switch name -> template text
	FS        fs.FS
}

// TestDef is one entry of tests.yaml (only what the lab needs).
type TestDef struct {
	ID   string `yaml:"id"`
	Mode string `yaml:"mode"`
}

// Fault is one fault in a scenario.
type Fault struct {
	Name   string `yaml:"fault" json:"fault"`
	Target string `yaml:"target,omitempty" json:"target,omitempty"`
}

// Scenario is one entry of scenarios.yaml.
type Scenario struct {
	Name       string   `yaml:"name"`
	At         string   `yaml:"at"`
	Taken      string   `yaml:"taken"`
	Sign       []string `yaml:"sign"`
	Faults     []Fault  `yaml:"faults"`
	Unverified []string `yaml:"unverified"`
}

// Load reads a design folder.
func Load(fsys fs.FS) (*Design, error) {
	d := &Design{Templates: map[string]string{}, FS: fsys}
	if err := readYAML(fsys, "site.yaml", &d.Site); err != nil {
		return nil, err
	}
	var tf struct {
		Tests []TestDef `yaml:"tests"`
	}
	if err := readYAML(fsys, "tests.yaml", &tf); err != nil {
		return nil, err
	}
	d.Tests = tf.Tests
	var sf struct {
		Scenarios []Scenario `yaml:"scenarios"`
	}
	if _, err := fs.Stat(fsys, "scenarios.yaml"); err == nil {
		if err := readYAML(fsys, "scenarios.yaml", &sf); err != nil {
			return nil, err
		}
	}
	d.Scenarios = sf.Scenarios
	for name, dev := range d.Site.Devices {
		if dev.BMC != nil {
			if err := labAddr(name+" bmc.addr", dev.BMC.Addr); err != nil {
				return nil, err
			}
			if !manifest.IsLabSerial(dev.BMC.Serial) {
				return nil, fmt.Errorf("%s bmc.serial %q must be a lab serial (%s, then upper-case letters, digits and dashes): the virtual site's stand-ins carry only lab serials", name, dev.BMC.Serial, manifest.LabSerialPrefix)
			}
		}
		if dev.PLC != nil {
			if err := labAddr(name+" plc.addr", dev.PLC.Addr); err != nil {
				return nil, err
			}
			c := dev.PLC.Cuttle
			if !manifest.ValidCuttleName(c.Instance) || !manifest.ValidCuttleName(c.Unit) {
				return nil, fmt.Errorf("%s plc.cuttle: instance %q and unit %q must be names (lower-case letters, digits, dashes)", name, c.Instance, c.Unit)
			}
			sys, err := manifest.ReadSystem(fsys, manifest.FormatArgonaut)
			if err != nil {
				return nil, fmt.Errorf("%s plc.cuttle: %w", name, err)
			}
			if hi, hu := sys.Has(c.Instance, c.Unit); !hi || !hu {
				return nil, fmt.Errorf("%s plc.cuttle: instance %q and unit %q must both be declared in cuttle/system.yaml", name, c.Instance, c.Unit)
			}
			if _, err := fs.Stat(fsys, dev.PLC.UnitDir()+"/nautilus.yaml"); err != nil {
				return nil, fmt.Errorf("%s plc.cuttle.unit: %w", name, err)
			}
		}
		if dev.Switch == nil {
			continue
		}
		if err := labAddr(name+" switch.mgmt", dev.Switch.Mgmt); err != nil {
			return nil, err
		}
		if want := manifest.LabSwitchHostKey(name); dev.Switch.HostKey != want {
			return nil, fmt.Errorf("%s switch.hostkey must be the lab's key for %s (%s): the virtual site's switches carry only lab keys", name, name, want)
		}
		b, err := fs.ReadFile(fsys, dev.Switch.Config)
		if err != nil {
			return nil, fmt.Errorf("switch %s: %w", name, err)
		}
		d.Templates[name] = string(b)
	}
	return d, nil
}

func readYAML(fsys fs.FS, name string, v any) error {
	b, err := fs.ReadFile(fsys, name)
	if err != nil {
		return err
	}
	if err := yamlfile.Unmarshal(b, v); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	return nil
}

// Nodes returns the servers (devices with a bmc), sorted.
func (d *Design) Nodes() []string { return d.names(func(v Device) bool { return v.BMC != nil }) }

// Switches returns the switches, sorted.
func (d *Design) Switches() []string { return d.names(func(v Device) bool { return v.Switch != nil }) }

// PLCs returns the PLCs, sorted.
func (d *Design) PLCs() []string { return d.names(func(v Device) bool { return v.PLC != nil }) }

func (d *Design) names(keep func(Device) bool) []string {
	var out []string
	for n, v := range d.Site.Devices {
		if keep(v) {
			out = append(out, n)
		}
	}
	sort.Strings(out)
	return out
}

func itoa(i int) string { return strconv.Itoa(i) }

// labAddr checks that a design address is a plain IPv4 address inside 10.99.0.0/16.
func labAddr(what, v string) error {
	a, err := netip.ParseAddr(v)
	if err != nil || !a.Is4() || !manifest.InLabSubnet(a) || a.String() != v {
		return fmt.Errorf("%s %q must be an address inside 10.99.0.0/16", what, v)
	}
	return nil
}
