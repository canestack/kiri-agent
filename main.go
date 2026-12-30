// Command kiri-agent is the Kiri agent (an early cut): it joins Kiri Deck with a one-time join code, keeps its
// agent token in a Secret, reports the cluster every minute, and reads (but does not yet act on) desired state and
// commands. See docs/deck-agent-api.md in kiri-cloud for the API.
package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
)

const agentVersion = "0.4.1"

type config struct {
	apiURL      string        // KIRI_API_URL, e.g. https://api.runkiri.com
	caFile      string        // KIRI_CA_FILE: extra CA to trust (a dev CA); the system roots are kept
	joinCode    string        // KIRI_JOIN_CODE: one-time kdj_ code, only needed until the token Secret exists
	tokenSecret string        // KIRI_TOKEN_SECRET: Secret in the agent's namespace that holds the agent token
	interval    time.Duration // KIRI_REPORT_INTERVAL
}

func main() {
	log := slog.New(slog.NewTextHandler(os.Stdout, nil))
	if len(os.Args) > 1 && os.Args[1] == "print-report" {
		// Print the full report this agent would send (no token involved), for checking it against the contract.
		k, err := newKube()
		if err != nil {
			log.Error("print-report", "err", err)
			os.Exit(1)
		}
		r, warn := buildReport(context.Background(), k, agentVersion)
		for _, w := range warn {
			fmt.Fprintln(os.Stderr, "warn:", w)
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		enc.Encode(r)
		return
	}
	cfg := config{
		apiURL:      strings.TrimRight(os.Getenv("KIRI_API_URL"), "/"),
		caFile:      os.Getenv("KIRI_CA_FILE"),
		joinCode:    strings.TrimSpace(os.Getenv("KIRI_JOIN_CODE")),
		tokenSecret: envOr("KIRI_TOKEN_SECRET", "kiri-agent-token"),
		interval:    60 * time.Second,
	}
	if v := os.Getenv("KIRI_REPORT_INTERVAL"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d < 10*time.Second {
			log.Error("KIRI_REPORT_INTERVAL must be a duration of at least 10s", "value", v)
			os.Exit(2)
		}
		cfg.interval = d
	}
	if !strings.HasPrefix(cfg.apiURL, "https://") {
		log.Error("KIRI_API_URL must be an https:// address")
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, log, cfg); err != nil && !errors.Is(err, context.Canceled) {
		log.Error("agent stopped", "err", err)
		os.Exit(1)
	}
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func run(ctx context.Context, log *slog.Logger, cfg config) error {
	k, err := newKube()
	if err != nil {
		return err
	}
	api, err := newAPI(cfg.apiURL, cfg.caFile)
	if err != nil {
		return err
	}
	log.Info("kiri agent starting", "version", agentVersion, "api", cfg.apiURL, "namespace", k.namespace, "interval", cfg.interval.String())

	for api.token == "" {
		if err := ensureToken(ctx, log, k, api, cfg); err != nil {
			log.Error("no agent token yet; trying again in a minute", "err", err)
			if !sleep(ctx, time.Minute) {
				return ctx.Err()
			}
		}
	}

	var lastCommands time.Time
	for {
		pending := tick(ctx, log, k, api)
		if pending > 0 || time.Since(lastCommands) >= 5*time.Minute {
			pollCommands(ctx, log, api)
			lastCommands = time.Now()
		}
		if !sleep(ctx, cfg.interval) {
			return ctx.Err()
		}
	}
}

// ensureToken loads the agent token from its Secret, or trades the join code for one and saves it there.
func ensureToken(ctx context.Context, log *slog.Logger, k *kube, api *apiClient, cfg config) error {
	path := "/api/v1/namespaces/" + k.namespace + "/secrets/" + cfg.tokenSecret
	var s secret
	err := k.get(ctx, path, &s)
	switch {
	case err == nil && len(s.Data["token"]) > 0:
		api.token = strings.TrimSpace(string(s.Data["token"]))
		log.Info("agent token loaded from secret", "secret", cfg.tokenSecret, "token", redact(api.token), "cluster", string(s.Data["cluster"]))
		return nil
	case err != nil && !isStatus(err, http.StatusNotFound):
		return fmt.Errorf("read token secret: %w", err)
	}
	if cfg.joinCode == "" {
		return fmt.Errorf("secret %s has no token and no join code was given (set joinCode)", cfg.tokenSecret)
	}
	var joined struct {
		ID        int64  `json:"id"`
		ClusterID int64  `json:"cluster_id"`
		Cluster   string `json:"cluster"`
		CreatedBy string `json:"created_by"`
		Token     string `json:"token"`
	}
	status, err := api.call(ctx, http.MethodPost, "/v1/deck/agent/join", map[string]string{"code": cfg.joinCode}, &joined)
	if err != nil {
		return fmt.Errorf("join (HTTP %d): %w", status, err)
	}
	if !strings.HasPrefix(joined.Token, "kda_") {
		return fmt.Errorf("join answered without an agent token")
	}
	ns := secret{
		APIVersion: "v1", Kind: "Secret", Type: "Opaque",
		Metadata:   objectMeta{Name: cfg.tokenSecret, Namespace: k.namespace, Labels: map[string]string{"app.kubernetes.io/name": "kiri-agent"}},
		StringData: map[string]string{"token": joined.Token, "cluster": joined.Cluster, "cluster_id": fmt.Sprint(joined.ClusterID)},
	}
	if s.Metadata.Name != "" { // the Secret exists but holds no token yet
		ns.Metadata = s.Metadata
		err = k.do(ctx, http.MethodPut, path, "", ns, nil)
	} else {
		err = k.do(ctx, http.MethodPost, "/api/v1/namespaces/"+k.namespace+"/secrets", "", ns, nil)
	}
	api.token = joined.Token // usable now even if saving fails; the next restart would need a new code
	if err != nil {
		log.Error("joined, but could not save the agent token; a restart will need a new join code", "err", err)
	}
	log.Info("joined Kiri Deck", "cluster", joined.Cluster, "cluster_id", joined.ClusterID, "installed_by", joined.CreatedBy, "token", redact(joined.Token))
	return nil
}

// tick sends one report and reads desired state; it returns pending_commands.
func tick(ctx context.Context, log *slog.Logger, k *kube, api *apiClient) int {
	start := time.Now()
	r, warn := buildReport(ctx, k, agentVersion)
	for _, w := range warn {
		log.Warn("report", "detail", w)
	}
	var res struct {
		ReceivedAt      time.Time `json:"received_at"`
		PendingCommands int       `json:"pending_commands"`
	}
	subjects := 0
	if r.Access != nil {
		subjects = len(r.Access.Subjects)
	}
	// An API from before team_gitops and releases[].managed_by refuses them. Send the older report then, and try
	// the full one again every 15 minutes, so the agent picks the new fields up once the API has them.
	gitops := gitopsSummary(r.TeamGitOps)
	if api.legacy && time.Since(api.legacySince) < 15*time.Minute {
		r = legacyReport(r)
	}
	// An API from before managed_by kiri-agent refuses the mark on the agent's own release. Send that release with
	// its plain stamp then, and try the mark again every 15 minutes.
	if api.noOwnMark && time.Since(api.noOwnMarkSince) < 15*time.Minute {
		r = withoutOwnMark(r)
	}
	status, err := api.call(ctx, http.MethodPost, "/v1/deck/agent/report", r, &res)
	if err != nil && status == http.StatusBadRequest && strings.Contains(err.Error(), "managed_by") && ownMarked(r) {
		if !api.noOwnMark {
			log.Warn("the API refused managed_by kiri-agent on the agent's own release; sending its plain stamp", "err", err)
		}
		api.noOwnMark, api.noOwnMarkSince = true, time.Now()
		r = withoutOwnMark(r)
		status, err = api.call(ctx, http.MethodPost, "/v1/deck/agent/report", r, &res)
	}
	if err == nil && api.noOwnMark && ownMarked(r) {
		log.Info("the API now takes managed_by kiri-agent")
		api.noOwnMark = false
	}
	if err != nil && status == http.StatusBadRequest && (strings.Contains(err.Error(), "unknown field") || strings.Contains(err.Error(), "unexpected field")) && r.TeamGitOps != nil {
		if !api.legacy {
			log.Warn("the API refused the newer report fields (team_gitops, releases[].managed_by); sending the older report", "err", err)
		}
		api.legacy, api.legacySince = true, time.Now()
		r = legacyReport(r)
		status, err = api.call(ctx, http.MethodPost, "/v1/deck/agent/report", r, &res)
	}
	if err == nil && api.legacy && r.TeamGitOps != nil {
		log.Info("the API now takes team_gitops and releases[].managed_by")
		api.legacy = false
	}
	if api.legacy {
		gitops += " (held back: older API)"
	}
	if err != nil {
		if status == http.StatusUnauthorized {
			log.Error("agent token refused (revoked?); delete the token secret and install with a new join code", "err", err)
		} else {
			log.Error("report failed", "status", status, "err", err)
		}
		return 0
	}
	log.Info("report sent", "kubernetes", r.KubernetesVersion, "nodes", fmt.Sprintf("%d/%d", r.Nodes.Ready, r.Nodes.Total),
		"pods", r.Pods, "failing_pods", len(r.FailingPods), "namespaces", len(r.Namespaces), "access_subjects", subjects,
		"releases", len(r.Releases), "gitops", gitops,
		"pending_commands", res.PendingCommands, "took", time.Since(start).Round(time.Millisecond).String())

	var desired json.RawMessage
	if status, err := api.call(ctx, http.MethodGet, "/v1/deck/agent/desired", nil, &desired); err != nil {
		log.Error("desired state failed", "status", status, "err", err)
	} else {
		log.Info("desired state (not applied yet)", "desired", compact(desired))
	}
	return res.PendingCommands
}

func pollCommands(ctx context.Context, log *slog.Logger, api *apiClient) {
	var cmds struct {
		Items []struct {
			ID        int64           `json:"id"`
			Kind      string          `json:"kind"`
			Payload   json.RawMessage `json:"payload"`
			CreatedAt time.Time       `json:"created_at"`
		} `json:"items"`
	}
	if status, err := api.call(ctx, http.MethodGet, "/v1/deck/agent/commands", nil, &cmds); err != nil {
		log.Error("commands failed", "status", status, "err", err)
		return
	}
	log.Info("commands read", "count", len(cmds.Items))
	for _, c := range cmds.Items {
		// This version only logs: no result is posted, so the command stays waiting for a real agent.
		log.Info("command (not carried out yet)", "id", c.ID, "kind", c.Kind, "payload", compact(c.Payload), "created_at", c.CreatedAt)
	}
}

// ── Kiri Cloud API client ────────────────────────────────────────────

type apiClient struct {
	base        string
	token       string
	legacy      bool // the API predates team_gitops and releases[].managed_by
	legacySince time.Time
	// The API predates managed_by kiri-agent (the mark on the agent's own release).
	noOwnMark      bool
	noOwnMarkSince time.Time
	hc             *http.Client
}

// legacyReport drops the fields an older API refuses.
func legacyReport(r report) report {
	r.TeamGitOps = nil
	rels := make([]release, len(r.Releases))
	for i, x := range r.Releases {
		x.ManagedBy, x.ManagedByKind, x.ManagedByName, x.ManagedByNamespace = "", "", "", ""
		rels[i] = x
	}
	r.Releases = rels
	return r
}

func newAPI(base, caFile string) (*apiClient, error) {
	pool, err := x509.SystemCertPool()
	if err != nil || pool == nil {
		pool = x509.NewCertPool()
	}
	if caFile != "" {
		pem, err := os.ReadFile(caFile)
		if err != nil {
			return nil, fmt.Errorf("read KIRI_CA_FILE: %w", err)
		}
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("KIRI_CA_FILE holds no certificates")
		}
	}
	return &apiClient{base: base, hc: &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{
		Proxy:           http.ProxyFromEnvironment,
		TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12},
	}}}, nil
}

func (a *apiClient) call(ctx context.Context, method, path string, in, out any) (int, error) {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return 0, err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, a.base+path, body)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "kiri-agent/"+agentVersion)
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if a.token != "" {
		req.Header.Set("Authorization", "Bearer "+a.token)
	}
	res, err := a.hc.Do(req)
	if err != nil {
		return 0, err
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 8<<20))
	if err != nil {
		return res.StatusCode, err
	}
	if res.StatusCode/100 != 2 {
		return res.StatusCode, fmt.Errorf("%s", strings.TrimSpace(string(raw[:min(len(raw), 500)])))
	}
	if out != nil && len(raw) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			return res.StatusCode, fmt.Errorf("decode answer: %w", err)
		}
	}
	return res.StatusCode, nil
}

func gitopsSummary(g *teamGitOps) string {
	if g == nil {
		return "not looked"
	}
	tools := []string{}
	for _, t := range g.Tools {
		tools = append(tools, t.Tool+"@"+t.Namespace)
	}
	return fmt.Sprintf("tools=%v apps=%d", tools, len(g.Apps))
}

func redact(tok string) string {
	if len(tok) <= 10 {
		return "****"
	}
	return tok[:8] + "…"
}

func compact(raw json.RawMessage) string {
	var b bytes.Buffer
	if json.Compact(&b, raw) != nil {
		return string(raw)
	}
	return b.String()
}

func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
