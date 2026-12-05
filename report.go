package main

import (
	"context"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// The report body, field for field as docs/deck-agent-api.md and api/internal/fleet/report.go define it. The API
// refuses unknown fields, so nothing extra goes in here.

type report struct {
	AgentVersion      string           `json:"agent_version"`
	KubernetesVersion string           `json:"kubernetes_version,omitempty"`
	ControlPlane      string           `json:"control_plane,omitempty"`
	Nodes             count            `json:"nodes"`
	NotReadyNodes     []string         `json:"not_ready_nodes,omitempty"`
	Pods              int              `json:"pods"`
	FailingPods       []failingPod     `json:"failing_pods"`
	Namespaces        []namespaceUsage `json:"namespaces,omitempty"`
	Releases          []release        `json:"releases,omitempty"`
	Access            *access          `json:"access,omitempty"`
	TeamGitOps        *teamGitOps      `json:"team_gitops,omitempty"`
}

type count struct {
	Ready int `json:"ready"`
	Total int `json:"total"`
}

type failingPod struct {
	Namespace string `json:"namespace"`
	Pod       string `json:"pod"`
	Restarts  int    `json:"restarts"`
	Reason    string `json:"reason"`
}

type namespaceUsage struct {
	Name         string  `json:"name"`
	CPUUsed      float64 `json:"cpu_used"`
	MemoryGBUsed float64 `json:"memory_gb_used"`
	Pods         int     `json:"pods"`
}

type access struct {
	Subjects []accessSubject `json:"subjects"`
}

type accessSubject struct {
	Kind            string          `json:"kind"`
	Name            string          `json:"name"`
	Namespace       string          `json:"namespace,omitempty"`
	Bindings        []accessBinding `json:"bindings"`
	PodsUsing       int             `json:"pods_using,omitempty"`
	LongLivedTokens int             `json:"long_lived_tokens,omitempty"`
}

type accessBinding struct {
	Kind      string `json:"kind"`
	Name      string `json:"name"`
	Namespace string `json:"namespace,omitempty"`
	Role      string `json:"role"`
	Kiri      bool   `json:"kiri,omitempty"`
}

const (
	maxList          = 2000 // every list in a report
	maxBindingsPerSA = 200  // bindings per access subject
	maxShort         = 200  // subject names and short texts
	maxText          = 1000 // messages
	kiriLabel        = "kiri.dev/managed"
)

var (
	versionRe = regexp.MustCompile(`^v?\d+\.\d+\.\d+[0-9A-Za-z.+-]*$`)
	nameRe    = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)
)

func oneOf(v string, allowed ...string) bool {
	for _, a := range allowed {
		if v == a {
			return true
		}
	}
	return false
}

// failing waits mean a container will not start by itself.
var failingWaits = map[string]bool{
	"CrashLoopBackOff": true, "ImagePullBackOff": true, "ErrImagePull": true, "CreateContainerConfigError": true,
	"CreateContainerError": true, "RunContainerError": true, "InvalidImageName": true,
}

// buildReport reads the cluster through the agent's read-only service account. A section the agent can't read
// (a 403, or metrics-server missing) is left out or zeroed and logged, never guessed.
func buildReport(ctx context.Context, k *kube, version string) (report, []string) {
	var warn []string
	r := report{AgentVersion: version, FailingPods: []failingPod{}}

	var v struct {
		GitVersion string `json:"gitVersion"`
	}
	if err := k.get(ctx, "/version", &v); err != nil {
		warn = append(warn, "version: "+err.Error())
	} else {
		r.KubernetesVersion = v.GitVersion
	}

	var nodes nodeList
	if err := k.get(ctx, "/api/v1/nodes", &nodes); err != nil {
		warn = append(warn, "nodes: "+err.Error())
	}
	for _, n := range nodes.Items {
		r.Nodes.Total++
		ready := false
		for _, c := range n.Status.Conditions {
			if c.Type == "Ready" && c.Status == "True" {
				ready = true
			}
		}
		if ready {
			r.Nodes.Ready++
		} else if len(r.NotReadyNodes) < maxList {
			r.NotReadyNodes = append(r.NotReadyNodes, n.Metadata.Name)
		}
		_, cp := n.Metadata.Labels["node-role.kubernetes.io/control-plane"]
		if cp && r.ControlPlane == "" {
			for _, a := range n.Status.Addresses {
				if a.Type == "InternalIP" {
					r.ControlPlane = a.Address
				}
			}
		}
	}

	var pods podList
	if err := k.get(ctx, "/api/v1/pods", &pods); err != nil {
		warn = append(warn, "pods: "+err.Error())
	}
	nsPods := map[string]int{}
	saPods := map[string]int{} // namespace/name -> running pods
	for _, p := range pods.Items {
		if p.Status.Phase == "Succeeded" {
			continue
		}
		if p.Status.Phase != "Failed" {
			r.Pods++
			nsPods[p.Metadata.Namespace]++
			sa := p.Spec.ServiceAccountName
			if sa == "" {
				sa = "default"
			}
			saPods[p.Metadata.Namespace+"/"+sa]++
		}
		if f, bad := podFailing(p); bad && len(r.FailingPods) < maxList {
			r.FailingPods = append(r.FailingPods, f)
		}
	}

	cpu, mem, err := namespaceMetrics(ctx, k)
	if err != nil {
		warn = append(warn, "metrics (cpu and memory sent as 0): "+err.Error())
	}
	var nss namespaceList
	if err := k.get(ctx, "/api/v1/namespaces", &nss); err != nil {
		warn = append(warn, "namespaces: "+err.Error())
	}
	for _, n := range nss.Items {
		if len(r.Namespaces) >= maxList {
			break
		}
		name := n.Metadata.Name
		r.Namespaces = append(r.Namespaces, namespaceUsage{Name: name, Pods: nsPods[name], CPUUsed: round(cpu[name], 3), MemoryGBUsed: round(mem[name]/(1<<30), 3)})
	}

	a, aw := readAccess(ctx, k, saPods)
	warn = append(warn, aw...)
	r.Access = a

	tg, argoApps, gw := readTeamGitOps(ctx, k, pods.Items, nss)
	warn = append(warn, gw...)
	r.TeamGitOps = tg
	haveArgo := false
	if tg != nil {
		for _, t := range tg.Tools {
			haveArgo = haveArgo || t.Tool == "argocd"
		}
	}
	rels, rw := readReleases(ctx, k, argoApps, haveArgo)
	warn = append(warn, rw...)
	r.Releases = rels
	return r, warn
}

func podFailing(p pod) (failingPod, bool) {
	f := failingPod{Namespace: p.Metadata.Namespace, Pod: p.Metadata.Name}
	all := append(append([]containerStatus{}, p.Status.InitContainerStatuses...), p.Status.ContainerStatuses...)
	bad := false
	for _, c := range all {
		f.Restarts += c.RestartCount
		if c.State.Waiting != nil && failingWaits[c.State.Waiting.Reason] {
			bad = true
			if f.Reason == "" || f.Reason == "CrashLoopBackOff" {
				// The last termination says why it crash loops (OOMKilled, Error); the wait reason is the fallback.
				f.Reason = c.State.Waiting.Reason
				if c.State.Waiting.Reason == "CrashLoopBackOff" && c.LastState.Terminated != nil && c.LastState.Terminated.Reason != "" {
					f.Reason = c.LastState.Terminated.Reason
				}
			}
		}
	}
	if p.Status.Phase == "Failed" {
		bad = true
		if f.Reason == "" {
			f.Reason = p.Status.Reason
		}
		if f.Reason == "" {
			f.Reason = "Failed"
		}
	}
	return f, bad
}

// readAccess lists every subject named in a RoleBinding or ClusterRoleBinding. Kubernetes' own plumbing is sent
// too: the API decides what to show, the agent only reports facts.
func readAccess(ctx context.Context, k *kube, saPods map[string]int) (*access, []string) {
	var crbs, rbs bindingList
	if err := k.get(ctx, "/apis/rbac.authorization.k8s.io/v1/clusterrolebindings", &crbs); err != nil {
		return nil, []string{"access left out: clusterrolebindings: " + err.Error()}
	}
	if err := k.get(ctx, "/apis/rbac.authorization.k8s.io/v1/rolebindings", &rbs); err != nil {
		return nil, []string{"access left out: rolebindings: " + err.Error()}
	}
	var warn []string
	// Long-lived tokens: Secrets of type kubernetes.io/service-account-token. Asked for as metadata only, so
	// no token value ever reaches the agent.
	tokens := map[string]int{}
	var secrets metadataList
	q := url.Values{"fieldSelector": {"type=kubernetes.io/service-account-token"}}
	if err := k.do(ctx, "GET", "/api/v1/secrets?"+q.Encode(), "application/json;as=PartialObjectMetadataList;g=meta.k8s.io;v=v1", nil, &secrets); err != nil {
		warn = append(warn, "long_lived_tokens sent as 0: "+err.Error())
	}
	for _, s := range secrets.Items {
		if sa := s.Metadata.Annotations["kubernetes.io/service-account.name"]; sa != "" {
			tokens[s.Metadata.Namespace+"/"+sa]++
		}
	}
	return buildAccess(crbs.Items, rbs.Items, saPods, tokens), warn
}

func buildAccess(crbs, rbs []rbacBinding, saPods, tokens map[string]int) *access {
	type key struct{ kind, ns, name string }
	subs := map[key]*accessSubject{}
	add := func(b rbacBinding, kind string) {
		ab := accessBinding{Kind: kind, Name: b.Metadata.Name, Role: b.RoleRef.Name, Kiri: b.Metadata.Labels[kiriLabel] == "true"}
		if kind == "RoleBinding" {
			ab.Namespace = b.Metadata.Namespace
		}
		for _, s := range b.Subjects {
			var k key
			switch s.Kind {
			case "User":
				k = key{"user", "", s.Name}
			case "Group":
				k = key{"group", "", s.Name}
			case "ServiceAccount":
				ns := s.Namespace
				if ns == "" && kind == "RoleBinding" {
					ns = b.Metadata.Namespace // a RoleBinding's service account defaults to its own namespace
				}
				if ns == "" {
					continue
				}
				k = key{"service_account", ns, s.Name}
			default:
				continue
			}
			if k.name == "" || len(k.name) > maxShort || len(k.ns) > 63 {
				continue
			}
			sub := subs[k]
			if sub == nil {
				sub = &accessSubject{Kind: k.kind, Name: k.name, Namespace: k.ns, Bindings: []accessBinding{}}
				if k.kind == "service_account" {
					sub.PodsUsing = saPods[k.ns+"/"+k.name]
					sub.LongLivedTokens = tokens[k.ns+"/"+k.name]
				}
				subs[k] = sub
			}
			if len(sub.Bindings) < maxBindingsPerSA && !hasBinding(sub.Bindings, ab) {
				sub.Bindings = append(sub.Bindings, ab)
			}
		}
	}
	for _, b := range crbs {
		add(b, "ClusterRoleBinding")
	}
	for _, b := range rbs {
		add(b, "RoleBinding")
	}
	out := &access{Subjects: []accessSubject{}}
	for _, s := range subs {
		out.Subjects = append(out.Subjects, *s)
	}
	sort.Slice(out.Subjects, func(i, j int) bool {
		a, b := out.Subjects[i], out.Subjects[j]
		return a.Kind+"\x00"+a.Namespace+"\x00"+a.Name < b.Kind+"\x00"+b.Namespace+"\x00"+b.Name
	})
	if len(out.Subjects) > maxList {
		out.Subjects = out.Subjects[:maxList]
	}
	return out
}

func hasBinding(bs []accessBinding, b accessBinding) bool {
	for _, x := range bs {
		if x == b {
			return true
		}
	}
	return false
}

// namespaceMetrics sums metrics-server's pod usage per namespace: CPU in cores, memory in bytes.
func namespaceMetrics(ctx context.Context, k *kube) (map[string]float64, map[string]float64, error) {
	cpu, mem := map[string]float64{}, map[string]float64{}
	var m podMetricsList
	if err := k.get(ctx, "/apis/metrics.k8s.io/v1beta1/pods", &m); err != nil {
		return cpu, mem, err
	}
	for _, p := range m.Items {
		for _, c := range p.Containers {
			if v, err := quantity(c.Usage["cpu"]); err == nil {
				cpu[p.Metadata.Namespace] += v
			}
			if v, err := quantity(c.Usage["memory"]); err == nil {
				mem[p.Metadata.Namespace] += v
			}
		}
	}
	return cpu, mem, nil
}

var suffixes = []struct {
	s string
	m float64
}{
	{"Ki", 1 << 10}, {"Mi", 1 << 20}, {"Gi", 1 << 30}, {"Ti", 1 << 40},
	{"n", 1e-9}, {"u", 1e-6}, {"m", 1e-3}, {"k", 1e3}, {"M", 1e6}, {"G", 1e9}, {"T", 1e12},
}

// quantity parses the Kubernetes quantities metrics-server sends ("12345678n", "250m", "1", "52716Ki").
func quantity(s string) (float64, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, fmt.Errorf("empty quantity")
	}
	for _, x := range suffixes {
		if strings.HasSuffix(s, x.s) {
			v, err := strconv.ParseFloat(strings.TrimSuffix(s, x.s), 64)
			return v * x.m, err
		}
	}
	return strconv.ParseFloat(s, 64)
}

func round(v float64, places int) float64 {
	p := 1.0
	for i := 0; i < places; i++ {
		p *= 10
	}
	return float64(int64(v*p+0.5)) / p
}
