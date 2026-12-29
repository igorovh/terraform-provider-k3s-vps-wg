package provider

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
	"gopkg.in/yaml.v3"
)

const (
	auditPolicyPath = "/etc/vpsk3s/audit-policy.yaml"
	auditLogPath    = "/var/log/kubernetes/audit/audit.log"
)

type AuditLogModel struct {
	Policy     types.String `tfsdk:"policy"`
	MaxAgeDays types.Int64  `tfsdk:"max_age_days"`
	MaxBackups types.Int64  `tfsdk:"max_backups"`
	MaxSizeMB  types.Int64  `tfsdk:"max_size_mb"`
}

type AuditLogConfig struct {
	Enabled    bool
	Policy     string
	MaxAgeDays int
	MaxBackups int
	MaxSizeMB  int
}

// auditPolicy mirrors audit.k8s.io/v1, so a typo fails the plan and not the API server.
type auditPolicy struct {
	APIVersion        string            `yaml:"apiVersion"`
	Kind              string            `yaml:"kind"`
	Metadata          map[string]any    `yaml:"metadata"`
	Rules             []auditPolicyRule `yaml:"rules"`
	OmitStages        []string          `yaml:"omitStages"`
	OmitManagedFields bool              `yaml:"omitManagedFields"`
}

type auditPolicyRule struct {
	Level             string                `yaml:"level"`
	Users             []string              `yaml:"users"`
	UserGroups        []string              `yaml:"userGroups"`
	Verbs             []string              `yaml:"verbs"`
	Resources         []auditGroupResources `yaml:"resources"`
	Namespaces        []string              `yaml:"namespaces"`
	NonResourceURLs   []string              `yaml:"nonResourceURLs"`
	OmitStages        []string              `yaml:"omitStages"`
	OmitManagedFields *bool                 `yaml:"omitManagedFields"`
}

type auditGroupResources struct {
	Group         string   `yaml:"group"`
	Resources     []string `yaml:"resources"`
	ResourceNames []string `yaml:"resourceNames"`
}

func auditLogAttribute() schema.SingleNestedAttribute {
	return schema.SingleNestedAttribute{
		Optional:            true,
		MarkdownDescription: "Kubernetes API audit log written to " + auditLogPath + " on every server node. Changing it restarts K3s on the servers.",
		Attributes: map[string]schema.Attribute{
			"policy":       schema.StringAttribute{Required: true, MarkdownDescription: "Audit policy YAML (audit.k8s.io/v1), e.g. file(\"audit-policy.yaml\")."},
			"max_age_days": schema.Int64Attribute{Optional: true, MarkdownDescription: "Days to keep rotated files. Default 14."},
			"max_backups":  schema.Int64Attribute{Optional: true, MarkdownDescription: "Rotated files to keep. Default 3."},
			"max_size_mb":  schema.Int64Attribute{Optional: true, MarkdownDescription: "File size in megabytes that starts a rotation. Default 50."},
		},
	}
}

func expandAuditLog(ctx context.Context, obj types.Object) AuditLogConfig {
	if obj.IsNull() || obj.IsUnknown() {
		return AuditLogConfig{}
	}
	var m AuditLogModel
	obj.As(ctx, &m, basetypes.ObjectAsOptions{})
	return AuditLogConfig{
		Enabled:    true,
		Policy:     valueStringDefault(m.Policy, ""),
		MaxAgeDays: valueIntDefault(m.MaxAgeDays, 14),
		MaxBackups: valueIntDefault(m.MaxBackups, 3),
		MaxSizeMB:  valueIntDefault(m.MaxSizeMB, 50),
	}
}

// auditPolicyUnknown is true while the policy comes from a resource that does not exist yet.
func auditPolicyUnknown(obj types.Object) bool {
	if obj.IsUnknown() {
		return true
	}
	policy, ok := obj.Attributes()["policy"]
	return ok && policy.IsUnknown()
}

func validateAuditLog(audit AuditLogConfig, k3s K3sConfig) diag.Diagnostics {
	var diags diag.Diagnostics
	if !audit.Enabled {
		return diags
	}
	if err := checkAuditPolicy(audit.Policy); err != nil {
		diags.AddAttributeError(pathRoot("audit_log"), "Invalid audit_log.policy", err.Error())
	}
	// Zero means "no limit" to the API server, which would fill the disk.
	if audit.MaxAgeDays < 1 || audit.MaxBackups < 1 || audit.MaxSizeMB < 1 {
		diags.AddAttributeError(pathRoot("audit_log"), "Invalid audit_log limits", "max_age_days, max_backups and max_size_mb must be at least 1.")
	}
	for _, arg := range k3s.ExtraServerArgs {
		if strings.HasPrefix(strings.TrimPrefix(strings.TrimSpace(arg), "--"), "kube-apiserver-arg") {
			diags.AddAttributeError(pathRoot("audit_log"), "audit_log conflicts with kube-apiserver-arg", "Remove kube-apiserver-arg from k3s.extra_server_args; a second key in config.yaml would replace the audit settings.")
			break
		}
	}
	return diags
}

func checkAuditPolicy(content string) error {
	decoder := yaml.NewDecoder(strings.NewReader(content))
	decoder.KnownFields(true)
	var policy auditPolicy
	if err := decoder.Decode(&policy); err != nil {
		return fmt.Errorf("the policy is not a valid audit.k8s.io/v1 Policy: %w", err)
	}
	if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
		return errors.New("the policy must be a single YAML document")
	}
	if policy.APIVersion != "audit.k8s.io/v1" || policy.Kind != "Policy" {
		return errors.New("the policy needs apiVersion audit.k8s.io/v1 and kind Policy")
	}
	if len(policy.Rules) == 0 {
		return errors.New("the policy has no rules")
	}
	for i, rule := range policy.Rules {
		switch rule.Level {
		case "None", "Metadata", "Request", "RequestResponse":
		default:
			return fmt.Errorf("rule %d has level %q; use None, Metadata, Request or RequestResponse", i+1, rule.Level)
		}
		if len(rule.NonResourceURLs) > 0 && (len(rule.Resources) > 0 || len(rule.Namespaces) > 0) {
			return fmt.Errorf("rule %d mixes nonResourceURLs with resources or namespaces", i+1)
		}
	}
	return nil
}

func renderAuditArgs(audit AuditLogConfig) string {
	if !audit.Enabled {
		return ""
	}
	var b strings.Builder
	b.WriteString("kube-apiserver-arg:\n")
	for _, arg := range []string{
		"audit-policy-file=" + auditPolicyPath,
		"audit-log-path=" + auditLogPath,
		fmt.Sprintf("audit-log-maxage=%d", audit.MaxAgeDays),
		fmt.Sprintf("audit-log-maxbackup=%d", audit.MaxBackups),
		fmt.Sprintf("audit-log-maxsize=%d", audit.MaxSizeMB),
	} {
		fmt.Fprintf(&b, "  - %q\n", arg)
	}
	return b.String()
}
