package main

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestBuildAccess(t *testing.T) {
	var crbs, rbs []rbacBinding
	must := func(s string, dst *[]rbacBinding) {
		if err := json.Unmarshal([]byte(s), dst); err != nil {
			t.Fatal(err)
		}
	}
	must(`[{"metadata":{"name":"chidi-edit"},"roleRef":{"name":"edit"},"subjects":[{"kind":"User","name":"chidi"}]},
	       {"metadata":{"name":"deploy-bot"},"roleRef":{"name":"cluster-admin"},"subjects":[{"kind":"ServiceAccount","name":"deploy-bot","namespace":"ci"}]},
	       {"metadata":{"name":"kiri-ada","labels":{"kiri.dev/managed":"true"}},"roleRef":{"name":"view"},"subjects":[{"kind":"User","name":"ada"}]}]`, &crbs)
	must(`[{"metadata":{"name":"dev-view","namespace":"shop"},"roleRef":{"name":"view"},"subjects":[{"kind":"Group","name":"dev"},{"kind":"ServiceAccount","name":"web"}]}]`, &rbs)
	a := buildAccess(crbs, rbs, map[string]int{"shop/web": 2}, map[string]int{"ci/deploy-bot": 1})
	b, _ := json.Marshal(a)
	got := string(b)
	for _, want := range []string{
		`{"kind":"group","name":"dev","bindings":[{"kind":"RoleBinding","name":"dev-view","namespace":"shop","role":"view"}]}`,
		`{"kind":"service_account","name":"deploy-bot","namespace":"ci","bindings":[{"kind":"ClusterRoleBinding","name":"deploy-bot","role":"cluster-admin"}],"long_lived_tokens":1}`,
		`{"kind":"service_account","name":"web","namespace":"shop","bindings":[{"kind":"RoleBinding","name":"dev-view","namespace":"shop","role":"view"}],"pods_using":2}`,
		`{"kind":"user","name":"ada","bindings":[{"kind":"ClusterRoleBinding","name":"kiri-ada","role":"view","kiri":true}]}`,
		`{"kind":"user","name":"chidi","bindings":[{"kind":"ClusterRoleBinding","name":"chidi-edit","role":"edit"}]}`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %s\nin %s", want, got)
		}
	}
}

func TestQuantity(t *testing.T) {
	for in, want := range map[string]float64{"250m": 0.25, "1": 1, "1500000000n": 1.5, "1024Ki": 1 << 20, "2Gi": 2 << 30} {
		if got, err := quantity(in); err != nil || got != want {
			t.Errorf("quantity(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
}

func TestPodFailing(t *testing.T) {
	var p pod
	json.Unmarshal([]byte(`{"metadata":{"name":"w","namespace":"n"},"status":{"phase":"Running","containerStatuses":[{"restartCount":7,"state":{"waiting":{"reason":"CrashLoopBackOff"}},"lastState":{"terminated":{"reason":"OOMKilled"}}}]}}`), &p)
	f, bad := podFailing(p)
	if !bad || f.Reason != "OOMKilled" || f.Restarts != 7 {
		t.Fatalf("got %+v %v", f, bad)
	}
}
