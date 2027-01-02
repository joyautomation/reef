package lab

import (
	"crypto/sha1" //nolint:gosec // git's object ids are SHA-1; this is not a security use
	"encoding/hex"
	"fmt"
	"io/fs"
	"path"
	"sort"
	"time"

	"github.com/joyautomation/reef/internal/manifest"
)

// KindInstance is the capture kind of an instance's state (`reef status --json`, schema
// reef.instance/v1). The target is the instance name.
const (
	KindInstance = "reef.instance/v1"
	InstanceFile = "instance.json"
)

// ReadInstance is the stand-in's `reef status --json`: no instance runs the virtual site, so the
// stand-in reports every unit the design assigns to the instance as applied, healthy
// and at the tree the design holds. The capture envelope says it is a stand-in (StandIn), which
// the gap report counts as a pass only on the virtual lab site.
func (d *Design) ReadInstance(instance string, taken time.Time) (Read, error) {
	var units []obj
	var names []string
	for _, n := range d.PLCs() {
		if c := d.Site.Devices[n].PLC.Cuttle; c.Instance == instance {
			names = append(names, c.Unit)
		}
	}
	if len(names) == 0 {
		return Read{}, fmt.Errorf("no PLC runs on instance %q", instance)
	}
	sort.Strings(names)
	commit := sha1.Sum([]byte("reef-lab stand-in " + instance))
	for _, u := range names {
		tree, err := GitTreeID(d.FS, manifest.FormatArgonaut.UnitDir(u))
		if err != nil {
			return Read{}, err
		}
		units = append(units, obj{"unit": u, "commit": hex.EncodeToString(commit[:]), "tree": tree,
			"applied_at": taken.UTC().Format(time.RFC3339), "apply_result": "ok", "health": "ok"})
	}
	doc := obj{"schema": "reef.instance/v1", "instance": instance, "units": units, "requests": []obj{}}
	return Read{Kind: KindInstance, Outcome: "ok", Source: instance, StandIn: true,
		Files: map[string][]byte{InstanceFile: jsonFile(doc)}}, nil
}

// Instances lists the instances the design's PLCs run on, sorted.
func (d *Design) Instances() []string {
	seen := map[string]bool{}
	var out []string
	for _, n := range d.PLCs() {
		if c := d.Site.Devices[n].PLC.Cuttle; c.Instance != "" && !seen[c.Instance] {
			seen[c.Instance] = true
			out = append(out, c.Instance)
		}
	}
	sort.Strings(out)
	return out
}

// GitTreeID is the git tree object id (SHA-1) of a folder of fsys, as git would store it if the
// folder were committed byte for byte: regular files at 100644 (100755 when any execute bit is
// set), folders as trees, no empty folder (git cannot hold one). A symbolic link or another
// irregular file is an error. The stand-in reports it as the tree it applied, and the gap report
// holds that to the committed tree of the design's unit.
func GitTreeID(fsys fs.FS, dir string) (string, error) {
	id, empty, err := treeID(fsys, dir)
	if err != nil {
		return "", err
	}
	if empty {
		return "", fmt.Errorf("%s holds no files", dir)
	}
	return id, nil
}

// systemIgnored is the .gitignore of the system repo (`**/retain.json`, `**/.bdseq`,
// `**/audit/`): files naut writes while it runs, which git never holds. The stand-in's tree must
// not change because a PLC ran in the folder.
func systemIgnored(name string, dir bool) bool {
	return dir && name == "audit" || !dir && (name == "retain.json" || name == ".bdseq")
}

func objectID(kind string, body []byte) [20]byte {
	h := sha1.New() //nolint:gosec
	fmt.Fprintf(h, "%s %d\x00", kind, len(body))
	h.Write(body)
	var id [20]byte
	copy(id[:], h.Sum(nil))
	return id
}

func treeID(fsys fs.FS, dir string) (string, bool, error) {
	ents, err := fs.ReadDir(fsys, dir)
	if err != nil {
		return "", false, err
	}
	type entry struct {
		sortName, mode, name string
		id                   [20]byte
	}
	var es []entry
	for _, e := range ents {
		p := path.Join(dir, e.Name())
		if systemIgnored(e.Name(), e.IsDir()) {
			continue
		}
		switch {
		case e.IsDir():
			sub, empty, err := treeID(fsys, p)
			if err != nil {
				return "", false, err
			}
			if empty {
				continue
			}
			raw, _ := hex.DecodeString(sub)
			var id [20]byte
			copy(id[:], raw)
			es = append(es, entry{e.Name() + "/", "40000", e.Name(), id})
		case e.Type().IsRegular():
			b, err := fs.ReadFile(fsys, p)
			if err != nil {
				return "", false, err
			}
			info, err := e.Info()
			if err != nil {
				return "", false, err
			}
			mode := "100644"
			if info.Mode()&0o111 != 0 {
				mode = "100755"
			}
			es = append(es, entry{e.Name(), mode, e.Name(), objectID("blob", b)})
		default:
			return "", false, fmt.Errorf("%s: not a regular file or folder", p)
		}
	}
	if len(es) == 0 {
		return "", true, nil
	}
	sort.Slice(es, func(i, j int) bool { return es[i].sortName < es[j].sortName })
	var body []byte
	for _, e := range es {
		body = append(body, []byte(e.mode+" "+e.name+"\x00")...)
		body = append(body, e.id[:]...)
	}
	id := objectID("tree", body)
	return hex.EncodeToString(id[:]), false, nil
}
