package main

import (
	"encoding/json"
	"testing"
)

func TestArgoToApp(t *testing.T) {
	var a argoApp
	json.Unmarshal([]byte(`{"metadata":{"name":"guestbook","namespace":"argocd"},
	  "spec":{"project":"default","source":{"repoURL":"https://user:pw@github.com/argoproj/argocd-example-apps.git","path":"guestbook","targetRevision":"HEAD"},"destination":{"namespace":"guestbook"}},
	  "status":{"sync":{"status":"OutOfSync","revision":"abc123"},"health":{"status":"Missing"}}}`), &a)
	g, ok := argoToApp(a)
	if !ok || g.RepoURL != "https://github.com/argoproj/argocd-example-apps.git" || g.Sync != "out_of_sync" || g.Health != "missing" || g.TargetNamespace != "guestbook" {
		t.Fatalf("got %+v", g)
	}
}

func TestFluxState(t *testing.T) {
	g := gitopsApp{}
	fluxState(&g, []condition{{Type: "Ready", Status: "False", Message: "boom"}}, false)
	if g.Sync != "failed" || g.Health != "degraded" || g.Message != "boom" {
		t.Fatalf("got %+v", g)
	}
	g = gitopsApp{}
	fluxState(&g, []condition{{Type: "Ready", Status: "True"}}, true)
	if g.Sync != "synced" || g.Health != "suspended" {
		t.Fatalf("got %+v", g)
	}
}

func TestStampOf(t *testing.T) {
	cases := []struct {
		m    objectMeta
		want stamp
	}{
		{objectMeta{Labels: map[string]string{"app.kubernetes.io/instance": "x"}, Annotations: map[string]string{"argocd.argoproj.io/tracking-id": "helm-guestbook:apps/Deployment:helm-guestbook/x"}}, stamp{"argocd", "Application", "helm-guestbook", ""}},
		{objectMeta{Labels: map[string]string{"helm.toolkit.fluxcd.io/name": "podinfo-helm", "helm.toolkit.fluxcd.io/namespace": "podinfo"}}, stamp{"flux", "HelmRelease", "podinfo-helm", "podinfo"}},
		{objectMeta{Labels: map[string]string{"app.kubernetes.io/instance": "x", "app.kubernetes.io/managed-by": "Helm"}}, stamp{by: "helm"}},
		{objectMeta{Labels: map[string]string{"app.kubernetes.io/instance": "x"}}, stamp{}},
	}
	for _, c := range cases {
		if got := stampOf(c.m); got != c.want {
			t.Errorf("stampOf(%v) = %+v, want %+v", c.m, got, c.want)
		}
	}
}

func TestChartLabel(t *testing.T) {
	m := chartLabelRe.FindStringSubmatch("k8s-dashboard-7.0.0-rc1")
	if m == nil || m[1] != "k8s-dashboard" || m[2] != "7.0.0-rc1" {
		t.Fatalf("got %v", m)
	}
}

func TestMarkOwn(t *testing.T) {
	rels := []release{
		{Name: "kiri-agent", Namespace: "kiri-agent", ManagedBy: "argocd", ManagedByKind: "Application", ManagedByName: "agent", ManagedByNamespace: "argocd"},
		{Name: "kiri-agent", Namespace: "lookalike", ManagedBy: "helm"}, // same chart and name, someone else's
		{Name: "cache", Namespace: "kiri-agent", ManagedBy: "kiri"},
	}
	markOwn(rels, "kiri-agent", "")
	if ownMarked(report{Releases: rels}) {
		t.Fatal("marked a release with no own release name")
	}
	markOwn(rels, "kiri-agent", "kiri-agent")
	if r := rels[0]; r.ManagedBy != "kiri-agent" || r.ManagedByKind != "" || r.ManagedByName != "" || r.ManagedByNamespace != "" || r.plain == nil {
		t.Errorf("own release %+v", r)
	}
	if rels[1].ManagedBy != "helm" || rels[2].ManagedBy != "kiri" {
		t.Errorf("marked someone else's release: %+v %+v", rels[1], rels[2])
	}
	b, _ := json.Marshal(rels[0])
	if string(b) != `{"name":"kiri-agent","namespace":"kiri-agent","chart":"","version":"","status":"","updated_at":"0001-01-01T00:00:00Z","managed_by":"kiri-agent"}` {
		t.Errorf("sent %s", b)
	}
	r := report{Releases: rels}
	old := withoutOwnMark(r)
	if ownMarked(old) || old.Releases[0].ManagedBy != "argocd" || old.Releases[0].ManagedByName != "agent" || old.Releases[0].ManagedByNamespace != "argocd" {
		t.Errorf("plain stamp not put back: %+v", old.Releases[0])
	}
	if !ownMarked(r) {
		t.Error("withoutOwnMark changed the report it was given")
	}
}
