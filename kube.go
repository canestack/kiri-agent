package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"time"
)

const saDir = "/var/run/secrets/kubernetes.io/serviceaccount"

// kube is a tiny read-mostly Kubernetes client over the pod's own service account. Standard library only, so the
// spike has no dependencies to vet.
type kube struct {
	base      string
	namespace string
	hc        *http.Client
	// The agent's own Helm release name, from its own pod (see ownRelease); ownRead once the pod has been read.
	own     string
	ownRead bool
}

// ownRelease names the agent's own Helm release: the chart sets the app.kubernetes.io/instance label on the agent's
// pod to the release name, and the release lives in the agent's namespace. The pod (the hostname is its name) is
// read once and the answer kept. "" when the pod carries no such label (installed without the chart): then no
// release is marked as the agent's. Never guessed from a chart name, since any chart can be called kiri-agent.
func (k *kube) ownRelease(ctx context.Context) (string, error) {
	if k.ownRead {
		return k.own, nil
	}
	pod, err := os.Hostname()
	if err != nil || pod == "" {
		return "", fmt.Errorf("own pod name: %v", err)
	}
	var p struct {
		Metadata objectMeta `json:"metadata"`
	}
	if err := k.do(ctx, http.MethodGet, "/api/v1/namespaces/"+k.namespace+"/pods/"+pod, "application/json;as=PartialObjectMetadata;g=meta.k8s.io;v=v1", nil, &p); err != nil {
		return "", fmt.Errorf("own pod %s: %w", pod, err)
	}
	k.own, k.ownRead = p.Metadata.Labels["app.kubernetes.io/instance"], true
	return k.own, nil
}

func newKube() (*kube, error) {
	host, port := os.Getenv("KUBERNETES_SERVICE_HOST"), os.Getenv("KUBERNETES_SERVICE_PORT")
	if host == "" || port == "" {
		return nil, fmt.Errorf("not running in a cluster (KUBERNETES_SERVICE_HOST is unset)")
	}
	caPEM, err := os.ReadFile(saDir + "/ca.crt")
	if err != nil {
		return nil, fmt.Errorf("read cluster CA: %w", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(caPEM) {
		return nil, fmt.Errorf("cluster CA has no certificates")
	}
	ns, err := os.ReadFile(saDir + "/namespace")
	if err != nil {
		return nil, fmt.Errorf("read namespace: %w", err)
	}
	return &kube{
		base:      "https://" + net.JoinHostPort(host, port),
		namespace: strings.TrimSpace(string(ns)),
		hc: &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{
			TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12},
		}},
	}, nil
}

type kubeError struct {
	Status int
	Body   string
}

func (e *kubeError) Error() string {
	return fmt.Sprintf("kubernetes answered %d: %s", e.Status, e.Body)
}

func isStatus(err error, code int) bool {
	ke, ok := err.(*kubeError)
	return ok && ke.Status == code
}

// do sends one request. The projected service account token rotates, so it is read again every time.
func (k *kube) do(ctx context.Context, method, path, accept string, in, out any) error {
	tok, err := os.ReadFile(saDir + "/token")
	if err != nil {
		return fmt.Errorf("read service account token: %w", err)
	}
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, k.base+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(tok)))
	if accept == "" {
		accept = "application/json"
	}
	req.Header.Set("Accept", accept)
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := k.hc.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 64<<20))
	if err != nil {
		return err
	}
	if res.StatusCode/100 != 2 {
		return &kubeError{Status: res.StatusCode, Body: strings.TrimSpace(string(raw[:min(len(raw), 300)]))}
	}
	if out != nil {
		return json.Unmarshal(raw, out)
	}
	return nil
}

func (k *kube) get(ctx context.Context, path string, out any) error {
	return k.do(ctx, http.MethodGet, path, "", nil, out)
}

// Only the fields the agent reads.

type objectMeta struct {
	Name              string            `json:"name"`
	CreationTimestamp time.Time         `json:"creationTimestamp,omitempty"`
	Namespace         string            `json:"namespace"`
	Labels            map[string]string `json:"labels"`
	Annotations       map[string]string `json:"annotations"`
}

type nodeList struct {
	Items []struct {
		Metadata objectMeta `json:"metadata"`
		Status   struct {
			Conditions []struct {
				Type   string `json:"type"`
				Status string `json:"status"`
			} `json:"conditions"`
			Addresses []struct {
				Type    string `json:"type"`
				Address string `json:"address"`
			} `json:"addresses"`
		} `json:"status"`
	} `json:"items"`
}

type containerStatus struct {
	RestartCount int `json:"restartCount"`
	State        struct {
		Waiting *struct {
			Reason string `json:"reason"`
		} `json:"waiting"`
	} `json:"state"`
	LastState struct {
		Terminated *struct {
			Reason string `json:"reason"`
		} `json:"terminated"`
	} `json:"lastState"`
}

type pod struct {
	Metadata objectMeta `json:"metadata"`
	Spec     struct {
		ServiceAccountName string `json:"serviceAccountName"`
		Containers         []struct {
			Image string `json:"image"`
		} `json:"containers"`
	} `json:"spec"`
	Status struct {
		Phase                 string            `json:"phase"`
		Reason                string            `json:"reason"`
		ContainerStatuses     []containerStatus `json:"containerStatuses"`
		InitContainerStatuses []containerStatus `json:"initContainerStatuses"`
	} `json:"status"`
}

type podList struct {
	Items []pod `json:"items"`
}

type namespaceList struct {
	Items []struct {
		Metadata objectMeta `json:"metadata"`
	} `json:"items"`
}

type rbacSubject struct {
	Kind      string `json:"kind"`
	Name      string `json:"name"`
	Namespace string `json:"namespace"`
}

type rbacBinding struct {
	Metadata objectMeta `json:"metadata"`
	RoleRef  struct {
		Kind string `json:"kind"`
		Name string `json:"name"`
	} `json:"roleRef"`
	Subjects []rbacSubject `json:"subjects"`
}

type bindingList struct {
	Items []rbacBinding `json:"items"`
}

type metadataList struct {
	Items []struct {
		Metadata objectMeta `json:"metadata"`
	} `json:"items"`
}

type podMetricsList struct {
	Items []struct {
		Metadata   objectMeta `json:"metadata"`
		Containers []struct {
			Usage map[string]string `json:"usage"`
		} `json:"containers"`
	} `json:"items"`
}

type secret struct {
	APIVersion string            `json:"apiVersion"`
	Kind       string            `json:"kind"`
	Metadata   objectMeta        `json:"metadata"`
	Type       string            `json:"type,omitempty"`
	StringData map[string]string `json:"stringData,omitempty"`
	Data       map[string][]byte `json:"data,omitempty"`
}
