package lab

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/joyautomation/reef/internal/swconf"
)

// NodeState is the rendered state of one BMC. Faults change it; the design never changes.
type NodeState struct {
	Down    bool // the BMC does not answer: a read is unreachable
	Serial  string
	BIOSVer string
	BMCVer  string
	Bios    map[string]string
	NTP     []string
}

// SwitchState is the rendered state of one switch.
type SwitchState struct {
	VLANs map[int]string
	Ports map[string]Port
}

// State is the whole stand-in state.
type State struct {
	Nodes    map[string]*NodeState
	Switches map[string]*SwitchState
	// Guests are the instances of each checked incus cluster, by guest ID; KubeNodes the Ready
	// state of each node of each checked kubernetes cluster (cluster ID, then node ID).
	Guests    map[string]*GuestState
	KubeNodes map[string]map[string]*KubeNodeState
	// PLCBroken is the PLCs whose project holds the plc-check fault's stray source.
	PLCBroken map[string]bool
}

// GuestState is one guest's instance: its Incus status ("Running", "Stopped") and the cluster
// member it sits on (a standalone host's guest sits on "none"). Type is the instance type it
// has (empty: the one its kind says), Host the standalone host that lists it (empty: the one the
// design names), Absent that no host lists it.
type GuestState struct {
	Status, Location string
	Type, Host       string
	Absent           bool
}

// KubeNodeState is a node's Ready condition status: "True", "False" or "Unknown".
type KubeNodeState struct{ Ready string }

// Baseline builds the state that matches the design exactly.
func (d *Design) Baseline() *State {
	st := &State{Nodes: map[string]*NodeState{}, Switches: map[string]*SwitchState{}, PLCBroken: map[string]bool{},
		Guests: map[string]*GuestState{}, KubeNodes: map[string]map[string]*KubeNodeState{}}
	for _, cid := range d.IncusClusters() {
		cl := d.Site.Clusters[cid]
		for _, gid := range d.guestsOf(cid) {
			g := d.Site.Guests[gid]
			loc := "none"
			if len(cl.Members) > 0 {
				loc = cl.Members[0]
			}
			for _, m := range cl.Members {
				if m == g.Prefer {
					loc = m
				}
			}
			status := "Running"
			if g.Expect == "stopped" {
				status = "Stopped"
			}
			st.Guests[gid] = &GuestState{Status: status, Location: loc}
		}
	}
	for _, hid := range d.IncusHosts() {
		for _, gid := range d.guestsOf(hid) {
			status := "Running"
			if d.Site.Guests[gid].Expect == "stopped" {
				status = "Stopped"
			}
			st.Guests[gid] = &GuestState{Status: status, Location: "none", Host: hid}
		}
	}
	for _, cid := range d.KubeClusters() {
		nodes := map[string]*KubeNodeState{}
		for _, ns := range d.Site.Clusters[cid].Nodes {
			for _, n := range ns {
				nodes[n] = &KubeNodeState{Ready: "True"}
			}
		}
		st.KubeNodes[cid] = nodes
	}
	for _, n := range d.Nodes() {
		b := d.Site.Devices[n].BMC
		bios := map[string]string{}
		for k, v := range b.BIOS {
			bios[k] = v
		}
		if b.PowerRestore != "" {
			bios["PowerRestorePolicy"] = b.PowerRestore
		}
		st.Nodes[n] = &NodeState{Serial: b.Serial, BIOSVer: b.Firmware.BIOS, BMCVer: b.Firmware.BMC,
			Bios: bios, NTP: append([]string(nil), b.NTP...)}
	}
	for _, s := range d.Switches() {
		sw := d.Site.Devices[s].Switch
		ss := &SwitchState{VLANs: map[int]string{}, Ports: map[string]Port{}}
		for k, v := range sw.VLANs {
			ss.VLANs[k] = v
		}
		for k, v := range sw.Ports {
			ss.Ports[k] = v
		}
		st.Switches[s] = ss
	}
	return st
}

func jsonFile(v any) []byte {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		panic(err) // the values are maps and strings: cannot fail
	}
	return buf.Bytes()
}

type obj = map[string]any

// RenderBMC returns the Redfish resources of one node, keyed by raw file name.
func RenderBMC(name string, n *NodeState) map[string][]byte {
	ntp := n.NTP
	if ntp == nil {
		ntp = []string{}
	}
	return map[string][]byte{
		"Systems-1.json": jsonFile(obj{
			"@odata.id": "/redfish/v1/Systems/1", "Id": "1", "Name": name, "Manufacturer": "ReefSim",
			"Model": "SIM-1U", "SerialNumber": n.Serial, "PowerState": "On", "BiosVersion": n.BIOSVer,
			"Status": obj{"State": "Enabled", "Health": "OK"},
		}),
		"Chassis-1.json": jsonFile(obj{
			"@odata.id": "/redfish/v1/Chassis/1", "Id": "1", "Name": name, "ChassisType": "RackMount",
			"SerialNumber": n.Serial,
		}),
		"Managers-1.json": jsonFile(obj{
			"@odata.id": "/redfish/v1/Managers/1", "Id": "1", "Name": name + "-bmc", "ManagerType": "BMC",
			"FirmwareVersion": n.BMCVer,
			"NTP":             obj{"ProtocolEnabled": len(ntp) > 0, "NTPServers": ntp},
		}),
		"Bios.json": jsonFile(obj{
			"@odata.id": "/redfish/v1/Systems/1/Bios", "Id": "Bios", "Name": "BIOS Configuration",
			"Attributes": n.Bios,
		}),
		"FirmwareInventory.json": jsonFile(obj{
			"@odata.id": "/redfish/v1/UpdateService/FirmwareInventory", "Name": "Firmware Inventory",
			"Members": []obj{
				{"Id": "BIOS", "Name": "BIOS", "Version": n.BIOSVer},
				{"Id": "BMC", "Name": "BMC", "Version": n.BMCVer},
			},
		}),
	}
}

// RenderSwitch returns running-config.txt, version.txt and vlan.txt for one switch. The
// config comes from the shared swconf renderer, fed with the (possibly drifted) state.
func (d *Design) RenderSwitch(name string, s *SwitchState) (map[string][]byte, error) {
	sw := d.Site.Devices[name].Switch
	data := swconf.Data{Hostname: name, Mgmt: sw.Mgmt}
	for id, n := range s.VLANs {
		data.VLANs = append(data.VLANs, swconf.VLAN{ID: id, Name: n})
	}
	sort.Slice(data.VLANs, func(i, j int) bool { return data.VLANs[i].ID < data.VLANs[j].ID })
	for n, p := range s.Ports {
		ids := make([]string, len(p.VLANs))
		for i, v := range p.VLANs {
			ids[i] = itoa(v)
		}
		data.Ports = append(data.Ports, swconf.Port{Name: n, Mode: p.Mode, Allowed: strings.Join(ids, ","), VLAN: p.VLAN})
	}
	sort.Slice(data.Ports, func(i, j int) bool { return data.Ports[i].Name < data.Ports[j].Name })
	cfg, err := swconf.Render(d.Templates[name], data)
	if err != nil {
		return nil, fmt.Errorf("switch %s template: %w", name, err)
	}
	var vt strings.Builder
	vt.WriteString("VLAN Name\n")
	for _, v := range data.VLANs {
		fmt.Fprintf(&vt, "%-4d %s\n", v.ID, v.Name)
	}
	ver := fmt.Sprintf("FSOS Software, Version %s\nHostname: %s\n", sw.Firmware, name)
	return map[string][]byte{
		"running-config.txt": []byte(cfg),
		"version.txt":        []byte(ver),
		"vlan.txt":           []byte(vt.String()),
	}, nil
}
