package provider

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

const testAuditPolicy = `apiVersion: audit.k8s.io/v1
kind: Policy
omitStages: [RequestReceived]
rules:
  - level: None
    verbs: [get, list, watch]
    resources:
      - group: coordination.k8s.io
        resources: [leases]
  - level: Metadata
`

func TestCheckAuditPolicy(t *testing.T) {
	cases := []struct {
		name, policy string
		wantErr      bool
	}{
		{"valid", testAuditPolicy, false},
		{"empty", "", true},
		{"unknown field", strings.Replace(testAuditPolicy, "verbs:", "verb:", 1), true},
		{"unknown level", strings.Replace(testAuditPolicy, "level: Metadata", "level: metadata", 1), true},
		{"wrong kind", strings.Replace(testAuditPolicy, "kind: Policy", "kind: ConfigMap", 1), true},
		{"no rules", "apiVersion: audit.k8s.io/v1\nkind: Policy\n", true},
		{"second document", testAuditPolicy + "---\nkind: Policy\n", true},
		{"URLs with resources", testAuditPolicy + "    nonResourceURLs: [/healthz]\n    namespaces: [default]\n", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := checkAuditPolicy(tc.policy); (err != nil) != tc.wantErr {
				t.Fatalf("checkAuditPolicy() error = %v, want error %v", err, tc.wantErr)
			}
		})
	}
}

func TestValidateAuditLog(t *testing.T) {
	valid := AuditLogConfig{Enabled: true, Policy: testAuditPolicy, MaxAgeDays: 14, MaxBackups: 3, MaxSizeMB: 50}
	unlimited := valid
	unlimited.MaxBackups = 0
	cases := []struct {
		name    string
		audit   AuditLogConfig
		k3s     K3sConfig
		wantErr bool
	}{
		{"valid", valid, K3sConfig{ExtraServerArgs: []string{"--etcd-expose-metrics=true"}}, false},
		{"block not set", AuditLogConfig{}, K3sConfig{ExtraServerArgs: []string{"--kube-apiserver-arg=v=2"}}, false},
		{"unlimited backups fill the disk", unlimited, K3sConfig{}, true},
		{"second kube-apiserver-arg key", valid, K3sConfig{ExtraServerArgs: []string{"--kube-apiserver-arg=v=2"}}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := validateAuditLog(tc.audit, tc.k3s).HasError(); got != tc.wantErr {
				t.Fatalf("validateAuditLog() error = %v, want %v", got, tc.wantErr)
			}
		})
	}
}

func TestRenderK3sConfigAuditLogOnlyOnServers(t *testing.T) {
	cfg := ClusterConfig{
		NodeNames: []string{"s1", "a1"},
		Nodes: map[string]NodeConfig{
			"s1": {Key: "s1", Name: "s1", Role: "server", PublicIP: "192.0.2.1"},
			"a1": {Key: "a1", Name: "a1", Role: "agent", PublicIP: "192.0.2.2"},
		},
	}
	if strings.Contains(renderK3sConfig(cfg, cfg.Nodes["s1"]), "kube-apiserver-arg") {
		t.Fatal("without audit_log the config must stay the same, so existing clusters do not restart K3s")
	}
	cfg.AuditLog = AuditLogConfig{Enabled: true, Policy: testAuditPolicy, MaxAgeDays: 14, MaxBackups: 3, MaxSizeMB: 50}
	if strings.Contains(renderK3sConfig(cfg, cfg.Nodes["a1"]), "audit") {
		t.Fatal("agents run no API server; an audit argument stops them from starting")
	}
	var parsed struct {
		Args []string `yaml:"kube-apiserver-arg"`
	}
	if err := yaml.Unmarshal([]byte(renderK3sConfig(cfg, cfg.Nodes["s1"])), &parsed); err != nil {
		t.Fatal(err)
	}
	want := "audit-policy-file=" + auditPolicyPath + " audit-log-path=" + auditLogPath + " audit-log-maxage=14 audit-log-maxbackup=3 audit-log-maxsize=50"
	if got := strings.Join(parsed.Args, " "); got != want {
		t.Fatalf("kube-apiserver-arg = %q, want %q", got, want)
	}
}

func TestK3sRestartCommandWaitsOnlyOnServers(t *testing.T) {
	server := k3sRestartCommand(NodeConfig{Name: "s1", Role: "server"}, "k3s")
	if !strings.Contains(server, "/readyz") || !strings.Contains(server, "node/s1") {
		t.Fatalf("a server must be ready before the next one restarts, got %q", server)
	}
	if agent := k3sRestartCommand(NodeConfig{Name: "a1", Role: "agent"}, "k3s-agent"); strings.Contains(agent, "kubectl") {
		t.Fatalf("agents have no kubeconfig, got %q", agent)
	}
}
