package main

import (
	"context"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// The report's team_gitops section and releases[] with managed_by, as docs/deck-agent-api.md describes them
// ("The team's own GitOps" and "Who keeps a release in place"). Read only: the agent never changes these objects.

type teamGitOps struct {
	Tools []gitopsTool `json:"tools"`
	Apps  []gitopsApp  `json:"apps"`
}

type gitopsTool struct {
	Tool      string `json:"tool"`
	Namespace string `json:"namespace"`
	Version   string `json:"version,omitempty"`
	URL       string `json:"url,omitempty"`
}

type gitopsApp struct {
	Tool            string     `json:"tool"`
	Kind            string     `json:"kind"`
	Name            string     `json:"name"`
	Namespace       string     `json:"namespace"`
	Project         string     `json:"project,omitempty"`
	TargetNamespace string     `json:"target_namespace,omitempty"`
	RepoURL         string     `json:"repo_url"`
	Path            string     `json:"path,omitempty"`
	Chart           string     `json:"chart,omitempty"`
	TargetRevision  string     `json:"target_revision,omitempty"`
	SyncedRevision  string     `json:"synced_revision,omitempty"`
	Sync            string     `json:"sync"`
	Health          string     `json:"health,omitempty"`
	LastSyncAt      *time.Time `json:"last_sync_at,omitempty"`
	Message         string     `json:"message,omitempty"`
}

type release struct {
	Name               string    `json:"name"`
	Namespace          string    `json:"namespace"`
	Chart              string    `json:"chart"`
	Version            string    `json:"version"`
	Status             string    `json:"status"`
	UpdatedAt          time.Time `json:"updated_at"`
	ManagedBy          string    `json:"managed_by,omitempty"`
	ManagedByKind      string    `json:"managed_by_kind,omitempty"`
	ManagedByName      string    `json:"managed_by_name,omitempty"`
	ManagedByNamespace string    `json:"managed_by_namespace,omitempty"`
	// plain is what the tools' stamps say about the agent's own release, sent instead of kiri-agent to an API
	// that doesn't take kiri-agent yet. Not sent otherwise.
	plain *stamp
}

// ── Kubernetes shapes (only what is read) ────────────────────────────

type condition struct {
	Type               string    `json:"type"`
	Status             string    `json:"status"`
	Message            string    `json:"message"`
	LastTransitionTime time.Time `json:"lastTransitionTime"`
}

type argoSource struct {
	RepoURL        string `json:"repoURL"`
	Path           string `json:"path"`
	Chart          string `json:"chart"`
	TargetRevision string `json:"targetRevision"`
	Helm           *struct {
		ReleaseName string `json:"releaseName"`
	} `json:"helm"`
}

type argoApp struct {
	Metadata objectMeta `json:"metadata"`
	Spec     struct {
		Project     string       `json:"project"`
		Source      *argoSource  `json:"source"`
		Sources     []argoSource `json:"sources"`
		Destination struct {
			Namespace string `json:"namespace"`
		} `json:"destination"`
	} `json:"spec"`
	Status struct {
		SourceType string `json:"sourceType"`
		Sync       struct {
			Status    string   `json:"status"`
			Revision  string   `json:"revision"`
			Revisions []string `json:"revisions"`
		} `json:"sync"`
		Health struct {
			Status string `json:"status"`
		} `json:"health"`
		OperationState *struct {
			Phase      string     `json:"phase"`
			Message    string     `json:"message"`
			FinishedAt *time.Time `json:"finishedAt"`
		} `json:"operationState"`
		Conditions []struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"conditions"`
	} `json:"status"`
}

type sourceRef struct {
	Kind      string `json:"kind"`
	Name      string `json:"name"`
	Namespace string `json:"namespace"`
}

type fluxStatus struct {
	LastAppliedRevision string      `json:"lastAppliedRevision"`
	Conditions          []condition `json:"conditions"`
}

type fluxKustomization struct {
	Metadata objectMeta `json:"metadata"`
	Spec     struct {
		Path            string    `json:"path"`
		TargetNamespace string    `json:"targetNamespace"`
		SourceRef       sourceRef `json:"sourceRef"`
		Suspend         bool      `json:"suspend"`
	} `json:"spec"`
	Status fluxStatus `json:"status"`
}

type fluxHelmRelease struct {
	Metadata objectMeta `json:"metadata"`
	Spec     struct {
		TargetNamespace string `json:"targetNamespace"`
		Suspend         bool   `json:"suspend"`
		Chart           *struct {
			Spec struct {
				Chart     string    `json:"chart"`
				Version   string    `json:"version"`
				SourceRef sourceRef `json:"sourceRef"`
			} `json:"spec"`
		} `json:"chart"`
		ChartRef *sourceRef `json:"chartRef"`
	} `json:"spec"`
	Status fluxStatus `json:"status"`
}

type fluxSource struct {
	Metadata objectMeta `json:"metadata"`
	Spec     struct {
		URL string            `json:"url"`
		Ref map[string]string `json:"ref"`
	} `json:"spec"`
}

type list[T any] struct {
	Items []T `json:"items"`
}

// ── team_gitops ──────────────────────────────────────────────────────

// readTeamGitOps finds Argo CD and Flux from their controllers' pods, then lists their apps. It returns nil (leave
// the section out: "not looked yet") when it could not look, and an empty section when it looked and found none.
func readTeamGitOps(ctx context.Context, k *kube, pods []pod, nss namespaceList) (*teamGitOps, []argoApp, []string) {
	var warn []string
	out := &teamGitOps{Tools: []gitopsTool{}, Apps: []gitopsApp{}}
	nsLabels := map[string]map[string]string{}
	for _, n := range nss.Items {
		nsLabels[n.Metadata.Name] = n.Metadata.Labels
	}
	seen := map[string]bool{}
	for _, p := range pods {
		l := p.Metadata.Labels
		switch {
		case l["app.kubernetes.io/name"] == "argocd-application-controller" && !seen["argocd"]:
			seen["argocd"] = true
			t := gitopsTool{Tool: "argocd", Namespace: p.Metadata.Namespace, Version: imageTag(p, "argocd")}
			var cm struct {
				Data map[string]string `json:"data"`
			}
			if err := k.get(ctx, "/api/v1/namespaces/"+p.Metadata.Namespace+"/configmaps/argocd-cm", &cm); err == nil {
				t.URL = webURL(cm.Data["url"])
			} else if !isStatus(err, 404) {
				warn = append(warn, "argocd-cm: "+err.Error())
			}
			out.Tools = append(out.Tools, t)
		case (l["app"] == "kustomize-controller" || l["app"] == "helm-controller") && !seen["flux"]:
			seen["flux"] = true
			t := gitopsTool{Tool: "flux", Namespace: p.Metadata.Namespace}
			if v := nsLabels[p.Metadata.Namespace]["app.kubernetes.io/version"]; versionRe.MatchString(v) {
				t.Version = v
			}
			out.Tools = append(out.Tools, t)
		}
	}

	var apps list[argoApp]
	if seen["argocd"] {
		if err := k.get(ctx, "/apis/argoproj.io/v1alpha1/applications", &apps); err != nil {
			return nil, nil, append(warn, "team_gitops left out: argo cd applications: "+err.Error())
		}
		for _, a := range apps.Items {
			if g, ok := argoToApp(a); ok {
				out.Apps = append(out.Apps, g)
			} else {
				warn = append(warn, "argo cd application "+a.Metadata.Namespace+"/"+a.Metadata.Name+" left out: no usable repo url")
			}
		}
	}
	if seen["flux"] {
		srcs, err := fluxSources(ctx, k)
		if err != nil {
			return nil, apps.Items, append(warn, "team_gitops left out: flux sources: "+err.Error())
		}
		var ks list[fluxKustomization]
		if err := k.get(ctx, "/apis/kustomize.toolkit.fluxcd.io/v1/kustomizations", &ks); err != nil && !isStatus(err, 404) {
			return nil, apps.Items, append(warn, "team_gitops left out: flux kustomizations: "+err.Error())
		}
		for _, x := range ks.Items {
			src := srcs[srcKey(x.Spec.SourceRef, x.Metadata.Namespace)]
			repo := cleanRepoURL(src.Spec.URL)
			if repo == "" {
				warn = append(warn, "flux kustomization "+x.Metadata.Namespace+"/"+x.Metadata.Name+" left out: no usable source url")
				continue
			}
			g := gitopsApp{Tool: "flux", Kind: "Kustomization", Name: x.Metadata.Name, Namespace: x.Metadata.Namespace,
				TargetNamespace: x.Spec.TargetNamespace, RepoURL: repo, Path: noSpace(x.Spec.Path, 500),
				TargetRevision: noSpace(refOf(src.Spec.Ref), maxShort), SyncedRevision: noSpace(x.Status.LastAppliedRevision, maxShort)}
			fluxState(&g, x.Status.Conditions, x.Spec.Suspend)
			out.Apps = append(out.Apps, g)
		}
		var hrs list[fluxHelmRelease]
		if err := k.get(ctx, "/apis/helm.toolkit.fluxcd.io/v2/helmreleases", &hrs); err != nil && !isStatus(err, 404) {
			return nil, apps.Items, append(warn, "team_gitops left out: flux helmreleases: "+err.Error())
		}
		for _, h := range hrs.Items {
			g := gitopsApp{Tool: "flux", Kind: "HelmRelease", Name: h.Metadata.Name, Namespace: h.Metadata.Namespace,
				TargetNamespace: h.Spec.TargetNamespace, SyncedRevision: noSpace(h.Status.LastAppliedRevision, maxShort)}
			switch {
			case h.Spec.Chart != nil:
				s := h.Spec.Chart.Spec
				g.Chart, g.TargetRevision = noSpace(s.Chart, maxShort), noSpace(s.Version, maxShort)
				g.RepoURL = cleanRepoURL(srcs[srcKey(s.SourceRef, h.Metadata.Namespace)].Spec.URL)
			case h.Spec.ChartRef != nil:
				src := srcs[srcKey(*h.Spec.ChartRef, h.Metadata.Namespace)]
				g.RepoURL, g.TargetRevision = cleanRepoURL(src.Spec.URL), noSpace(refOf(src.Spec.Ref), maxShort)
			}
			if g.RepoURL == "" {
				warn = append(warn, "flux helmrelease "+h.Metadata.Namespace+"/"+h.Metadata.Name+" left out: no usable source url")
				continue
			}
			fluxState(&g, h.Status.Conditions, h.Spec.Suspend)
			out.Apps = append(out.Apps, g)
		}
	}
	if len(out.Apps) > maxList {
		out.Apps = out.Apps[:maxList]
	}
	return out, apps.Items, warn
}

func argoToApp(a argoApp) (gitopsApp, bool) {
	src := a.Spec.Source
	if src == nil && len(a.Spec.Sources) > 0 {
		src = &a.Spec.Sources[0] // a multi-source Application sends its first source
	}
	if src == nil {
		return gitopsApp{}, false
	}
	repo := cleanRepoURL(src.RepoURL)
	if repo == "" {
		return gitopsApp{}, false
	}
	st := a.Status
	g := gitopsApp{Tool: "argocd", Kind: "Application", Name: a.Metadata.Name, Namespace: a.Metadata.Namespace,
		Project: noSpace(a.Spec.Project, 253), TargetNamespace: a.Spec.Destination.Namespace, RepoURL: repo,
		Path: noSpace(src.Path, 500), Chart: noSpace(src.Chart, maxShort), TargetRevision: noSpace(src.TargetRevision, maxShort)}
	g.SyncedRevision = st.Sync.Revision
	if g.SyncedRevision == "" && len(st.Sync.Revisions) > 0 {
		g.SyncedRevision = st.Sync.Revisions[0]
	}
	g.SyncedRevision = noSpace(g.SyncedRevision, maxShort)
	op := st.OperationState
	switch {
	case op != nil && (op.Phase == "Failed" || op.Phase == "Error"):
		g.Sync, g.Message = "failed", clip(op.Message, maxText)
	case op != nil && (op.Phase == "Running" || op.Phase == "Terminating"):
		g.Sync = "progressing"
	case st.Sync.Status == "Synced":
		g.Sync = "synced"
	case st.Sync.Status == "OutOfSync":
		g.Sync = "out_of_sync"
	default:
		g.Sync = "unknown"
	}
	if op != nil {
		g.LastSyncAt = op.FinishedAt
	}
	if g.Message == "" {
		for _, c := range st.Conditions {
			if strings.Contains(c.Type, "Error") {
				g.Message = clip(c.Message, maxText)
				break
			}
		}
	}
	if h := strings.ToLower(st.Health.Status); oneOf(h, "healthy", "progressing", "degraded", "suspended", "missing", "unknown") {
		g.Health = h
	}
	if !nameRe.MatchString(g.TargetNamespace) {
		g.TargetNamespace = ""
	}
	return g, true
}

// fluxState maps a Flux object's conditions onto sync and health as the contract says.
func fluxState(g *gitopsApp, conds []condition, suspended bool) {
	var ready, reconciling *condition
	for i := range conds {
		switch conds[i].Type {
		case "Ready":
			ready = &conds[i]
		case "Reconciling":
			if conds[i].Status == "True" {
				reconciling = &conds[i]
			}
		}
	}
	g.Sync, g.Health = "unknown", "unknown"
	switch {
	case ready != nil && ready.Status == "True":
		g.Sync, g.Health = "synced", "healthy"
	case ready != nil && ready.Status == "False":
		g.Sync, g.Health, g.Message = "failed", "degraded", clip(ready.Message, maxText)
	case reconciling != nil:
		g.Sync, g.Health = "progressing", "progressing"
	}
	if reconciling != nil && !suspended && g.Sync != "synced" {
		g.Sync = "progressing"
	}
	if ready != nil && !ready.LastTransitionTime.IsZero() {
		t := ready.LastTransitionTime
		g.LastSyncAt = &t
	}
	if suspended {
		g.Health = "suspended" // a suspended object keeps its last sync result
	}
	if !nameRe.MatchString(g.TargetNamespace) {
		g.TargetNamespace = ""
	}
}

func fluxSources(ctx context.Context, k *kube) (map[string]fluxSource, error) {
	out := map[string]fluxSource{}
	for kind, paths := range map[string][]string{
		"GitRepository":  {"/apis/source.toolkit.fluxcd.io/v1/gitrepositories"},
		"HelmRepository": {"/apis/source.toolkit.fluxcd.io/v1/helmrepositories"},
		"OCIRepository":  {"/apis/source.toolkit.fluxcd.io/v1/ocirepositories", "/apis/source.toolkit.fluxcd.io/v1beta2/ocirepositories"},
	} {
		for _, p := range paths {
			var l list[fluxSource]
			err := k.get(ctx, p, &l)
			if isStatus(err, 404) {
				continue
			}
			if err != nil {
				return nil, err
			}
			for _, s := range l.Items {
				out[kind+"/"+s.Metadata.Namespace+"/"+s.Metadata.Name] = s
			}
			break
		}
	}
	return out, nil
}

func srcKey(r sourceRef, defNS string) string {
	ns := r.Namespace
	if ns == "" {
		ns = defNS
	}
	return r.Kind + "/" + ns + "/" + r.Name
}

func refOf(ref map[string]string) string {
	for _, k := range []string{"tag", "semver", "branch", "name", "commit", "digest"} {
		if v := ref[k]; v != "" {
			return v
		}
	}
	return ""
}

var sourceURLRe = regexp.MustCompile(`^(https://|http://|ssh://|oci://|git@)\S+$`)

// cleanRepoURL strips any login from a source address; "" when it isn't one the API takes.
func cleanRepoURL(v string) string {
	v = strings.TrimSpace(v)
	if !sourceURLRe.MatchString(v) || len(v) > 500 {
		return ""
	}
	if strings.HasPrefix(v, "git@") {
		return v
	}
	u, err := url.Parse(v)
	if err != nil || u.Host == "" {
		return ""
	}
	if u.User != nil {
		if u.Scheme == "ssh" {
			u.User = url.User(u.User.Username()) // an ssh user name is no secret; a password is
		} else {
			u.User = nil
		}
	}
	return u.String()
}

func webURL(v string) string {
	u, err := url.Parse(strings.TrimSpace(v))
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || len(v) > 500 {
		return ""
	}
	return u.String()
}

func imageTag(p pod, contains string) string {
	for _, c := range p.Spec.Containers {
		if !strings.Contains(c.Image, contains) {
			continue
		}
		img := c.Image
		if i := strings.Index(img, "@"); i >= 0 {
			img = img[:i]
		}
		if i := strings.LastIndex(img, ":"); i >= 0 && !strings.Contains(img[i:], "/") {
			if tag := img[i+1:]; versionRe.MatchString(tag) {
				return tag
			}
		}
	}
	return ""
}

func noSpace(v string, limit int) string {
	if strings.ContainsAny(v, " \t\r\n") || len(v) > limit {
		return ""
	}
	return v
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

// ── releases[] with managed_by ───────────────────────────────────────

var chartLabelRe = regexp.MustCompile(`^(.+?)-(v?\d+\.\d+\S*)$`)

type stamp struct{ by, kind, name, ns string }

// readReleases reports every Helm release from the metadata of its release Secrets (never their contents) and the
// objects it made, plus Argo CD Applications that render a Helm chart themselves (they leave no release Secret).
// The chart and its version come from the objects' helm.sh/chart label; a release whose objects carry none is
// left out and logged, since the contract needs both.
func readReleases(ctx context.Context, k *kube, apps []argoApp, haveArgo bool) ([]release, []string) {
	var warn []string
	var secrets metadataList
	if err := k.do(ctx, "GET", "/api/v1/secrets?labelSelector=owner%3Dhelm", "application/json;as=PartialObjectMetadataList;g=meta.k8s.io;v=v1", nil, &secrets); err != nil {
		return nil, []string{"releases left out: helm release secrets: " + err.Error()}
	}
	type relKey struct{ ns, name string }
	type rel struct {
		rev     int
		status  string
		updated time.Time
		kiri    bool
	}
	latest := map[relKey]rel{}
	for _, s := range secrets.Items {
		l := s.Metadata.Labels
		rev, _ := strconv.Atoi(l["version"])
		key := relKey{s.Metadata.Namespace, l["name"]}
		if key.name == "" || rev < latest[key].rev {
			continue
		}
		r := rel{rev: rev, status: l["status"], kiri: l["runkiri.com/installed-by"] == "kiri", updated: s.Metadata.CreationTimestamp}
		if sec, err := strconv.ParseInt(l["modifiedAt"], 10, 64); err == nil {
			r.updated = time.Unix(sec, 0).UTC()
		}
		latest[key] = r
	}

	// What each release's objects say: the chart label and who stamped them.
	charts := map[relKey]string{}
	stamps := map[relKey]stamp{}
	argoCharts := map[string]string{} // Argo CD app name -> helm.sh/chart of what it renders
	for _, p := range []string{"/apis/apps/v1/deployments", "/apis/apps/v1/statefulsets", "/apis/apps/v1/daemonsets", "/api/v1/services"} {
		var objs metadataList
		if err := k.do(ctx, "GET", p, "application/json;as=PartialObjectMetadataList;g=meta.k8s.io;v=v1", nil, &objs); err != nil {
			warn = append(warn, "releases: "+p+": "+err.Error())
			continue
		}
		for _, o := range objs.Items {
			m := o.Metadata
			st := stampOf(m)
			chart := chartLabel(m)
			// For finding the chart an Argo CD app rendered, its tracking id alone is enough (it's Argo CD's own).
			if tid := m.Annotations["argocd.argoproj.io/tracking-id"]; tid != "" && chart != "" {
				app, _, _ := strings.Cut(tid, ":")
				if i := strings.Index(app, "_"); i > 0 {
					app = app[i+1:]
				}
				if argoCharts[app] == "" {
					argoCharts[app] = chart
				}
			}
			name := m.Annotations["meta.helm.sh/release-name"]
			if name == "" {
				continue
			}
			ns := m.Annotations["meta.helm.sh/release-namespace"]
			if ns == "" {
				ns = m.Namespace
			}
			key := relKey{ns, name}
			if chart != "" && charts[key] == "" {
				charts[key] = chart
			}
			if rank(st.by) > rank(stamps[key].by) {
				stamps[key] = st
			}
		}
	}

	var out []release
	for key, r := range latest {
		status := map[string]string{"deployed": "deployed", "failed": "failed", "pending-install": "pending",
			"pending-upgrade": "pending", "pending-rollback": "pending", "uninstalling": "pending"}[r.status]
		if status == "" {
			continue // superseded or uninstalled history
		}
		m := chartLabelRe.FindStringSubmatch(charts[key])
		if m == nil {
			warn = append(warn, "release "+key.ns+"/"+key.name+" left out: its objects carry no helm.sh/chart label")
			continue
		}
		rl := release{Name: key.name, Namespace: key.ns, Chart: m[1], Version: m[2], Status: status, UpdatedAt: r.updated}
		st := stamps[key]
		switch {
		case st.by == "argocd" || st.by == "flux":
			rl.ManagedBy, rl.ManagedByKind, rl.ManagedByName, rl.ManagedByNamespace = st.by, st.kind, st.name, st.ns
		case r.kiri:
			rl.ManagedBy = "kiri"
		default:
			rl.ManagedBy = "helm" // a Helm release Secret and no other stamp
		}
		out = append(out, rl)
	}

	// Argo CD Applications that render a Helm chart leave no release Secret: report them as releases it keeps.
	if haveArgo {
		for _, a := range apps {
			src := a.Spec.Source
			if src == nil && len(a.Spec.Sources) > 0 {
				src = &a.Spec.Sources[0]
			}
			if src == nil || (src.Chart == "" && a.Status.SourceType != "Helm") {
				continue
			}
			name := a.Metadata.Name
			if src.Helm != nil && src.Helm.ReleaseName != "" {
				name = src.Helm.ReleaseName
			}
			ns := a.Spec.Destination.Namespace
			if _, dup := latest[relKey{ns, name}]; dup || !nameRe.MatchString(name) || !nameRe.MatchString(ns) {
				continue
			}
			chart, version := src.Chart, src.TargetRevision
			if chart == "" { // a chart in a Git folder: the rendered objects name it
				if m := chartLabelRe.FindStringSubmatch(argoCharts[a.Metadata.Name]); m != nil {
					chart, version = m[1], m[2]
				}
			}
			if chart == "" || version == "" {
				warn = append(warn, "argo cd helm app "+a.Metadata.Namespace+"/"+a.Metadata.Name+" not reported as a release: chart unknown")
				continue
			}
			status := "deployed"
			if op := a.Status.OperationState; op != nil && (op.Phase == "Failed" || op.Phase == "Error") {
				status = "failed"
			} else if op != nil && op.Phase == "Running" {
				status = "pending"
			}
			updated := time.Now().UTC()
			if op := a.Status.OperationState; op != nil && op.FinishedAt != nil {
				updated = *op.FinishedAt
			}
			out = append(out, release{Name: name, Namespace: ns, Chart: clip(chart, maxShort), Version: clip(version, 64), Status: status, UpdatedAt: updated,
				ManagedBy: "argocd", ManagedByKind: "Application", ManagedByName: a.Metadata.Name, ManagedByNamespace: a.Metadata.Namespace})
		}
	}
	own, err := k.ownRelease(ctx)
	if err != nil {
		warn = append(warn, "the agent's own release is not marked: "+err.Error())
	}
	markOwn(out, k.namespace, own)
	sort.Slice(out, func(i, j int) bool { return out[i].Namespace+"/"+out[i].Name < out[j].Namespace+"/"+out[j].Name })
	if len(out) > maxList {
		out = out[:maxList]
	}
	return out, warn
}

// markOwn marks the agent's own release (name own in the agent's namespace ns) as managed_by kiri-agent, so Kiri
// never offers to upgrade or uninstall the agent from Apps. It replaces any other stamp on that one release, and
// keeps it in plain for an API that doesn't take kiri-agent yet. Nothing is marked when own is "".
func markOwn(rels []release, ns, own string) {
	if own == "" {
		return
	}
	for i := range rels {
		r := &rels[i]
		if r.Namespace != ns || r.Name != own {
			continue
		}
		r.plain = &stamp{by: r.ManagedBy, kind: r.ManagedByKind, name: r.ManagedByName, ns: r.ManagedByNamespace}
		r.ManagedBy, r.ManagedByKind, r.ManagedByName, r.ManagedByNamespace = "kiri-agent", "", "", ""
		return // Helm release names are unique in a namespace
	}
}

// withoutOwnMark sends the agent's own release with its plain stamp, for an API that refuses kiri-agent.
func withoutOwnMark(r report) report {
	rels := make([]release, len(r.Releases))
	for i, x := range r.Releases {
		if x.plain != nil {
			x.ManagedBy, x.ManagedByKind, x.ManagedByName, x.ManagedByNamespace = x.plain.by, x.plain.kind, x.plain.name, x.plain.ns
			x.plain = nil
		}
		rels[i] = x
	}
	r.Releases = rels
	return r
}

// ownMarked says whether a report marks the agent's own release.
func ownMarked(r report) bool {
	for _, x := range r.Releases {
		if x.ManagedBy == "kiri-agent" {
			return true
		}
	}
	return false
}

// chartLabel is the object's helm.sh/chart label, or the older chart label on charts from before Helm's
// recommended labels (heritage=Helm).
func chartLabel(m objectMeta) string {
	if c := m.Labels["helm.sh/chart"]; c != "" {
		return c
	}
	if m.Labels["heritage"] == "Helm" {
		return m.Labels["chart"]
	}
	return ""
}

// stampOf reads who keeps an object in place, in the contract's order (argocd, then flux, then helm).
func stampOf(m objectMeta) stamp {
	l, a := m.Labels, m.Annotations
	if tid := a["argocd.argoproj.io/tracking-id"]; tid != "" && l["app.kubernetes.io/instance"] != "" {
		name, _, _ := strings.Cut(tid, ":")
		ns := ""
		if i := strings.Index(name, "_"); i > 0 { // apps in any namespace: "<namespace>_<name>"
			ns, name = name[:i], name[i+1:]
		}
		return objStamp("argocd", "Application", name, ns)
	}
	if n := l["argocd.argoproj.io/instance"]; n != "" {
		return objStamp("argocd", "Application", n, "")
	}
	if n := l["helm.toolkit.fluxcd.io/name"]; n != "" {
		return objStamp("flux", "HelmRelease", n, l["helm.toolkit.fluxcd.io/namespace"])
	}
	if n := l["kustomize.toolkit.fluxcd.io/name"]; n != "" {
		return objStamp("flux", "Kustomization", n, l["kustomize.toolkit.fluxcd.io/namespace"])
	}
	if l["app.kubernetes.io/managed-by"] == "Helm" {
		return stamp{by: "helm"}
	}
	return stamp{}
}

var objectNameRe = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9.-]{0,251}[a-z0-9])?$`)

func objStamp(by, kind, name, ns string) stamp {
	s := stamp{by: by, kind: kind}
	if objectNameRe.MatchString(name) {
		s.name = name
	}
	if nameRe.MatchString(ns) {
		s.ns = ns
	}
	return s
}

func rank(by string) int {
	return map[string]int{"argocd": 3, "flux": 2, "helm": 1}[by]
}
