package lab

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// Capture kinds of the incus and kube layers (docs/GAP-REPORT.md section 3b). The raw files are
// what `incus ... --format json` and `kubectl get ... -o json` print; the stand-ins here render
// the same shapes (a subset of the fields), marked as stand-ins in the capture envelope.
const (
	KindIncus          = "incus-inventory/v1"
	IncusClusterFile   = "cluster.json"
	IncusInstancesFile = "instances.json"
	IncusProfilesFile  = "profiles.json"

	KindKube            = "kube-inventory/v1"
	KubeNodesFile       = "nodes.json"
	KubeVersionFile     = "version.json"
	KubeNamespacesFile  = "namespaces.json"
	KubeDeploymentsFile = "deployments.json"
)

// IncusClusters lists the incus clusters the design holds to a capture (they carry an incus
// block), sorted. KubeClusters lists the kubernetes ones.
func (d *Design) IncusClusters() []string {
	return d.clusters(func(c Cluster) bool { return c.Kind == "incus-cluster" && c.Incus != nil })
}

// IncusHosts lists the standalone Incus hosts the design holds to a capture (devices with an
// incus block), sorted.
func (d *Design) IncusHosts() []string {
	return d.names(func(v Device) bool { return v.Incus != nil })
}

func (d *Design) KubeClusters() []string {
	return d.clusters(func(c Cluster) bool { return c.Kind == "kubernetes" && c.Kube != nil })
}

func (d *Design) clusters(keep func(Cluster) bool) []string {
	var out []string
	for id, c := range d.Site.Clusters {
		if keep(c) {
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return out
}

// guestsOf lists the guests placed in a cluster, sorted.
func (d *Design) guestsOf(cluster string) []string {
	var out []string
	for id, g := range d.Site.Guests {
		if g.In == cluster {
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return out
}

func (d *Design) allGuests() []string {
	var out []string
	for id := range d.Site.Guests {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

// instanceName is the Incus instance a guest stands for: its match value for the cluster's
// guest-placement label.
func (d *Design) instanceName(cluster, guest string) string {
	cl, isCluster := d.Site.Clusters[cluster]
	if !isCluster { // a standalone host's guests are named by `instance`
		return d.Site.Guests[guest].Match["instance"]
	}
	if cl.GuestPlacement == nil {
		return guest
	}
	return d.Site.Guests[guest].Match[cl.GuestPlacement.GuestLabel]
}

const synthCommit = "0000000000000000000000000000000000000000"

// ReadIncusInventory is the stand-in's `incus cluster list`, `incus list` and `incus profile
// list` of the cluster's project: the design's guests where the state puts them. The source is
// the project, as a collector of a real cluster would report it.
func (d *Design) ReadIncusInventory(st *State, cluster string) (Read, error) {
	cl, ok := d.Site.Clusters[cluster]
	if !ok || cl.Incus == nil || cl.Kind != "incus-cluster" {
		return Read{}, fmt.Errorf("%q is not an incus cluster the design holds to a capture", cluster)
	}
	project := cl.Incus.Project
	members := []obj{}
	for _, m := range cl.Members {
		members = append(members, obj{"server_name": m, "url": "https://" + m + ".lab.invalid:8443", "database": true,
			"status": "Online", "message": "Fully operational", "architecture": "x86_64", "failure_domain": "default",
			"description": "", "roles": []string{"database"}})
	}
	instances := []obj{}
	used := []string{}
	for _, gid := range d.guestsOf(cluster) {
		g, ok := st.Guests[gid]
		if !ok {
			return Read{}, fmt.Errorf("no state for guest %q", gid)
		}
		if g.Absent {
			continue
		}
		name := d.instanceName(cluster, gid)
		instances = append(instances, d.instance(name, d.Site.Guests[gid].Kind, g, project))
		used = append(used, "/1.0/instances/"+name+"?project="+project)
	}
	sort.Slice(instances, func(i, j int) bool { return instances[i]["name"].(string) < instances[j]["name"].(string) })
	sort.Strings(used)
	profiles := []obj{{"name": "default", "description": "Default profile of the project", "project": project,
		"config": obj{}, "devices": obj{}, "used_by": used}}
	return Read{Kind: KindIncus, Outcome: "ok", Source: project, StandIn: true, Files: map[string][]byte{
		IncusClusterFile: jsonFile(members), IncusInstancesFile: jsonFile(instances), IncusProfilesFile: jsonFile(profiles)}}, nil
}

// instance renders one `incus list` entry.
func (d *Design) instance(name, kind string, g *GuestState, project string) obj {
	code := 103
	if g.Status == "Stopped" {
		code = 102
	}
	typ := g.Type
	if typ == "" {
		typ = "virtual-machine"
		if kind == "container" {
			typ = "container"
		}
	}
	return obj{"name": name, "type": typ, "status": g.Status, "status_code": code,
		"location": g.Location, "project": project, "architecture": "x86_64", "ephemeral": false, "stateful": false,
		"description": "", "profiles": []string{"default"}, "config": obj{}, "devices": obj{},
		"created_at": "2026-12-01T00:00:00Z"}
}

// ReadIncusHostInventory is the stand-in's `incus list` of a standalone host's project: the
// guests of the design that the state puts on this host (a guest the wrong-host fault moved is
// listed on the other host), with no location, as a host that is not clustered reports.
func (d *Design) ReadIncusHostInventory(st *State, host string) (Read, error) {
	dev, ok := d.Site.Devices[host]
	if !ok || dev.Incus == nil {
		return Read{}, fmt.Errorf("%q is not a standalone incus host the design holds to a capture", host)
	}
	project := dev.Incus.Project
	instances := []obj{}
	for _, gid := range d.allGuests() {
		g, ok := st.Guests[gid]
		if !ok {
			continue
		}
		gd := d.Site.Guests[gid]
		if _, standalone := d.Site.Devices[gd.In]; !standalone || d.Site.Devices[gd.In].Incus == nil || g.Absent || g.Host != host {
			continue
		}
		instances = append(instances, d.instance(d.instanceName(gd.In, gid), gd.Kind, g, project))
	}
	sort.Slice(instances, func(i, j int) bool { return instances[i]["name"].(string) < instances[j]["name"].(string) })
	return Read{Kind: KindIncus, Outcome: "ok", Source: project, StandIn: true, Files: map[string][]byte{
		IncusInstancesFile: jsonFile(instances)}}, nil
}

// KubeAPIAddr is the host:port a kubernetes cluster's API is at, from the design.
func (d *Design) KubeAPIAddr(cluster string) string {
	cl := d.Site.Clusters[cluster]
	port := 6443
	if cl.API != nil && cl.API.Port != 0 {
		port = cl.API.Port
	}
	vip := ""
	if cl.API != nil {
		vip = cl.API.VIP
	}
	if strings.Contains(vip, ":") { // an IPv6 address
		vip = "[" + vip + "]"
	}
	return vip + ":" + strconv.Itoa(port)
}

// ReadKubeInventory is the stand-in's `kubectl get nodes|namespaces|deployments -A -o json` and
// `kubectl get --raw /version`.
func (d *Design) ReadKubeInventory(st *State, cluster string) (Read, error) {
	cl, ok := d.Site.Clusters[cluster]
	if !ok || cl.Kube == nil || cl.Kind != "kubernetes" {
		return Read{}, fmt.Errorf("%q is not a kubernetes cluster the design holds to a capture", cluster)
	}
	version := "v1.31.4"
	if cl.Kube.Version != "" {
		version = cl.Kube.Version + ".4"
		if len(splitDots(cl.Kube.Version)) >= 3 {
			version = cl.Kube.Version
		}
	}
	nodes := []obj{}
	roles := make([]string, 0, len(cl.Nodes))
	for r := range cl.Nodes {
		roles = append(roles, r)
	}
	sort.Strings(roles)
	for _, role := range roles {
		for _, n := range cl.Nodes[role] {
			ns, ok := st.KubeNodes[cluster][n]
			if !ok {
				return Read{}, fmt.Errorf("no state for node %q", n)
			}
			reason := "KubeletReady"
			if ns.Ready != "True" {
				reason = "KubeletNotReady"
			}
			nodes = append(nodes, obj{"apiVersion": "v1", "kind": "Node",
				"metadata": obj{"name": n, "labels": obj{"kubernetes.io/hostname": n, "node-role.kubernetes.io/" + role: ""}},
				"status": obj{"conditions": []obj{{"type": "Ready", "status": ns.Ready, "reason": reason}},
					"nodeInfo": obj{"kubeletVersion": version}}})
		}
	}
	sort.Slice(nodes, func(i, j int) bool {
		return nodes[i]["metadata"].(obj)["name"].(string) < nodes[j]["metadata"].(obj)["name"].(string)
	})
	list := func(items []obj) []byte {
		return jsonFile(obj{"apiVersion": "v1", "kind": "List", "metadata": obj{"resourceVersion": ""}, "items": items})
	}
	namespaces := []obj{}
	for _, n := range []string{"default", "kube-node-lease", "kube-public", "kube-system"} {
		namespaces = append(namespaces, obj{"apiVersion": "v1", "kind": "Namespace", "metadata": obj{"name": n},
			"status": obj{"phase": "Active"}})
	}
	deployments := []obj{{"apiVersion": "apps/v1", "kind": "Deployment", "metadata": obj{"name": "coredns", "namespace": "kube-system"},
		"spec": obj{"replicas": 2, "selector": obj{"matchLabels": obj{"k8s-app": "kube-dns"}},
			"template": obj{"metadata": obj{"labels": obj{"k8s-app": "kube-dns"}},
				"spec": obj{"containers": []obj{{"name": "coredns", "image": "registry.lab.invalid/coredns:1.11"}}}}}}}
	major, minor := versionParts(version)
	ver := obj{"major": major, "minor": minor, "gitVersion": version, "gitCommit": synthCommit, "gitTreeState": "clean",
		"buildDate": "2026-12-01T00:00:00Z", "goVersion": "go1.23", "compiler": "gc", "platform": "linux/amd64"}
	return Read{Kind: KindKube, Outcome: "ok", Source: d.KubeAPIAddr(cluster), StandIn: true, Files: map[string][]byte{
		KubeNodesFile: list(nodes), KubeNamespacesFile: list(namespaces), KubeDeploymentsFile: list(deployments),
		KubeVersionFile: jsonFile(ver)}}, nil
}

func splitDots(s string) []string {
	var out []string
	cur := ""
	for _, c := range s {
		if c == '.' {
			out = append(out, cur)
			cur = ""
			continue
		}
		cur += string(c)
	}
	return append(out, cur)
}

func versionParts(v string) (major, minor string) {
	p := splitDots(v[1:])
	return p[0], p[1]
}
