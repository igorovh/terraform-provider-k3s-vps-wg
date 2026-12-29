package provider

import (
	"context"
	"fmt"
	"net"
	"regexp"
	"sort"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

var nodeAttrTypes = map[string]attr.Type{
	"public_ip":            types.StringType,
	"role":                 types.StringType,
	"hostname":             types.StringType,
	"ssh_user":             types.StringType,
	"ssh_port":             types.Int64Type,
	"ssh_password":         types.StringType,
	"ssh_private_key":      types.StringType,
	"ssh_private_key_path": types.StringType,
	"name":                 types.StringType,
	"private_ip":           types.StringType,
	"wireguard_public_key": types.StringType,
	"status":               types.StringType,
}

var nodeObjectType = types.ObjectType{AttrTypes: nodeAttrTypes}

func nodesAttribute() schema.ListNestedAttribute {
	return schema.ListNestedAttribute{
		Required:            true,
		MarkdownDescription: "Cluster nodes. Stable node identity is hostname when set, otherwise public_ip.",
		NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
			"public_ip":            schema.StringAttribute{Required: true},
			"role":                 schema.StringAttribute{Required: true, MarkdownDescription: "Node role: server or agent."},
			"hostname":             schema.StringAttribute{Optional: true},
			"ssh_user":             schema.StringAttribute{Optional: true},
			"ssh_port":             schema.Int64Attribute{Optional: true},
			"ssh_password":         schema.StringAttribute{Optional: true, Sensitive: true},
			"ssh_private_key":      schema.StringAttribute{Optional: true, Sensitive: true},
			"ssh_private_key_path": schema.StringAttribute{Optional: true},
			"name":                 schema.StringAttribute{Computed: true},
			"private_ip":           schema.StringAttribute{Computed: true},
			"wireguard_public_key": schema.StringAttribute{Computed: true},
			"status":               schema.StringAttribute{Computed: true},
		}},
	}
}

func wireGuardAttribute() schema.SingleNestedAttribute {
	return schema.SingleNestedAttribute{
		Optional: true,
		Attributes: map[string]schema.Attribute{
			"enabled":   schema.BoolAttribute{Optional: true},
			"interface": schema.StringAttribute{Optional: true},
			"subnet":    schema.StringAttribute{Optional: true},
			"port":      schema.Int64Attribute{Optional: true},
			"mtu":       schema.Int64Attribute{Optional: true},
		},
	}
}

func k3sAttribute() schema.SingleNestedAttribute {
	return schema.SingleNestedAttribute{
		Optional: true,
		Attributes: map[string]schema.Attribute{
			"channel":               schema.StringAttribute{Optional: true},
			"cluster_cidr":          schema.StringAttribute{Optional: true},
			"service_cidr":          schema.StringAttribute{Optional: true},
			"disable_components":    schema.ListAttribute{Optional: true, ElementType: types.StringType},
			"write_kubeconfig_mode": schema.StringAttribute{Optional: true},
			"install_open_iscsi":    schema.BoolAttribute{Optional: true},
			"install_nfs_common":    schema.BoolAttribute{Optional: true},
			"extra_server_args":     schema.ListAttribute{Optional: true, ElementType: types.StringType},
			"extra_agent_args":      schema.ListAttribute{Optional: true, ElementType: types.StringType},
			"token":                 schema.StringAttribute{Optional: true, Sensitive: true, MarkdownDescription: "Join token for all nodes. Overrides the generated `k3s_token`; changing it on a running cluster requires `k3s token rotate` first."},
		},
	}
}

func firewallAttribute() schema.SingleNestedAttribute {
	return schema.SingleNestedAttribute{
		Optional: true,
		Attributes: map[string]schema.Attribute{
			"enabled":           schema.BoolAttribute{Optional: true},
			"backend":           schema.StringAttribute{Optional: true},
			"ssh_allowed_cidrs": schema.ListAttribute{Optional: true, ElementType: types.StringType},
			"admin_cidrs":       schema.ListAttribute{Optional: true, ElementType: types.StringType},
			"allow_http":        schema.BoolAttribute{Optional: true},
			"allow_https":       schema.BoolAttribute{Optional: true},
			"allow_kube_api":    schema.BoolAttribute{Optional: true},
			"extra_tcp_ports":   schema.ListAttribute{Optional: true, ElementType: types.Int64Type},
			"extra_udp_ports":   schema.ListAttribute{Optional: true, ElementType: types.Int64Type},
		},
	}
}

func addonsAttribute() schema.SingleNestedAttribute {
	return schema.SingleNestedAttribute{
		Optional: true,
		Attributes: map[string]schema.Attribute{
			"traefik": schema.SingleNestedAttribute{Optional: true, Attributes: map[string]schema.Attribute{
				"mode":          schema.StringAttribute{Optional: true},
				"namespace":     schema.StringAttribute{Optional: true},
				"chart_version": schema.StringAttribute{Optional: true},
				"values_yaml":   schema.StringAttribute{Optional: true, Sensitive: true},
			}},
			"longhorn": schema.SingleNestedAttribute{Optional: true, Attributes: map[string]schema.Attribute{
				"enabled":       schema.BoolAttribute{Optional: true},
				"namespace":     schema.StringAttribute{Optional: true},
				"chart_version": schema.StringAttribute{Optional: true},
				"storage_classes": schema.MapNestedAttribute{Optional: true, NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
					"name":            schema.StringAttribute{Required: true},
					"number_replicas": schema.Int64Attribute{Required: true},
					"reclaim_policy":  schema.StringAttribute{Required: true},
					"default_class":   schema.BoolAttribute{Optional: true},
				}}},
			}},
		},
	}
}

func adminPeerAttribute() schema.SingleNestedAttribute {
	return schema.SingleNestedAttribute{
		Optional: true,
		Attributes: map[string]schema.Attribute{
			"enabled": schema.BoolAttribute{Optional: true},
			"name":    schema.StringAttribute{Optional: true},
			"wg_ip":   schema.StringAttribute{Optional: true},
		},
	}
}

func adminPeersAttribute() schema.MapNestedAttribute {
	return schema.MapNestedAttribute{
		Optional:            true,
		MarkdownDescription: "Additional WireGuard admin peers keyed by peer name. If public_key is provided, no private key is generated or stored for that peer.",
		NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
			"public_key": schema.StringAttribute{Optional: true, MarkdownDescription: "Existing WireGuard public key for this peer. If omitted, the provider generates a keypair and returns a config in admin_wireguard_configs."},
			"wg_ip":      schema.StringAttribute{Optional: true, MarkdownDescription: "Optional fixed WireGuard IP for this peer."},
		}},
	}
}

func dnsAttribute() schema.SingleNestedAttribute {
	return schema.SingleNestedAttribute{
		Optional:            true,
		MarkdownDescription: "When set, K3s uses a provider-managed resolv.conf instead of the host one, so search domains injected by the VPS image never reach pods.",
		Attributes: map[string]schema.Attribute{
			"nameservers":    schema.ListAttribute{Optional: true, ElementType: types.StringType, MarkdownDescription: "Up to 3 upstream nameservers. Defaults to the non-loopback nameservers of each node."},
			"search_domains": schema.ListAttribute{Optional: true, ElementType: types.StringType, MarkdownDescription: "Search domains for pods using dnsPolicy Default and for CoreDNS. Defaults to none."},
		},
	}
}

func sysctlAttribute() schema.MapAttribute {
	return schema.MapAttribute{
		Optional:            true,
		ElementType:         types.StringType,
		MarkdownDescription: "Kernel parameters written to /etc/sysctl.d/90-vpsk3s.conf and applied on every node, e.g. { \"net.mptcp.enabled\" = \"0\" }.",
	}
}

func kubeletConfigAttribute() schema.MapAttribute {
	return schema.MapAttribute{
		Optional:            true,
		ElementType:         types.StringType,
		MarkdownDescription: "Top-level KubeletConfiguration fields written as a K3s kubelet drop-in on every node, e.g. { imageMaximumGCAge = \"168h\" }. Changing it restarts K3s.",
	}
}

func journaldAttribute() schema.SingleNestedAttribute {
	return schema.SingleNestedAttribute{
		Optional:            true,
		MarkdownDescription: "systemd-journald limits written to /etc/systemd/journald.conf.d/90-vpsk3s.conf on every node.",
		Attributes: map[string]schema.Attribute{
			"system_max_use": schema.StringAttribute{Optional: true, MarkdownDescription: "SystemMaxUse, e.g. \"1G\". The journald default is 10% of the filesystem, capped at 4G."},
		},
	}
}

func sshdAttribute() schema.SingleNestedAttribute {
	return schema.SingleNestedAttribute{
		Optional:            true,
		MarkdownDescription: "sshd settings written to /etc/ssh/sshd_config.d/10-vpsk3s.conf on every node. Setting the block applies the hardened defaults.",
		Attributes: map[string]schema.Attribute{
			"password_authentication": schema.BoolAttribute{Optional: true, MarkdownDescription: "PasswordAuthentication. Defaults to false, which also sets KbdInteractiveAuthentication no."},
			"permit_root_login":       schema.StringAttribute{Optional: true, MarkdownDescription: "PermitRootLogin: yes, prohibit-password, forced-commands-only or no. Defaults to prohibit-password."},
			"max_auth_tries":          schema.Int64Attribute{Optional: true, MarkdownDescription: "MaxAuthTries. Defaults to 3."},
			"x11_forwarding":          schema.BoolAttribute{Optional: true, MarkdownDescription: "X11Forwarding. Defaults to false."},
		},
	}
}

func fail2banAttribute() schema.SingleNestedAttribute {
	return schema.SingleNestedAttribute{
		Optional:            true,
		MarkdownDescription: "Installs fail2ban with an sshd jail on every node. Localhost, the WireGuard subnet, node public IPs and firewall.admin_cidrs are never banned.",
		Attributes: map[string]schema.Attribute{
			"enabled":           schema.BoolAttribute{Optional: true, MarkdownDescription: "Defaults to true when the block is set. false removes the jail and stops fail2ban."},
			"maxretry":          schema.Int64Attribute{Optional: true, MarkdownDescription: "Failures within findtime that trigger a ban. Defaults to 5."},
			"findtime":          schema.StringAttribute{Optional: true, MarkdownDescription: "fail2ban duration such as 10m. Defaults to 10m."},
			"bantime":           schema.StringAttribute{Optional: true, MarkdownDescription: "First ban length. Defaults to 1h."},
			"bantime_increment": schema.BoolAttribute{Optional: true, MarkdownDescription: "Ban repeat offenders for longer each time. Defaults to true."},
			"bantime_max":       schema.StringAttribute{Optional: true, MarkdownDescription: "Upper limit for incremented bans. Defaults to 1w."},
			"ignore_cidrs":      schema.ListAttribute{Optional: true, ElementType: types.StringType, MarkdownDescription: "Extra IPs or CIDRs that are never banned."},
		},
	}
}

func sshOverWireGuardAttribute() schema.SingleNestedAttribute {
	return schema.SingleNestedAttribute{
		Optional:            true,
		MarkdownDescription: "Connect to nodes over their WireGuard IP and fall back to public_ip only for nodes not yet in the mesh. Required for firewall.ssh_allowed_cidrs = [].",
		Attributes: map[string]schema.Attribute{
			"enabled": schema.BoolAttribute{Optional: true, MarkdownDescription: "Defaults to true when the block is set."},
			"port":    schema.Int64Attribute{Optional: true, MarkdownDescription: "Port sshd listens on, used with the WireGuard IP. Defaults to 22; node ssh_port stays the public, possibly forwarded, port."},
		},
	}
}

func validatePlan(ctx context.Context, plan ClusterResourceModel) diag.Diagnostics {
	var diags diag.Diagnostics
	var nodes []NodeModel
	diags.Append(plan.Nodes.ElementsAs(ctx, &nodes, false)...)
	if diags.HasError() {
		return diags
	}
	if len(nodes) == 0 {
		diags.AddAttributeError(pathRoot("nodes"), "No nodes configured", "At least one node with role server is required.")
		return diags
	}
	servers := 0
	publicIPs := map[string]int{}
	hostnames := map[string]int{}
	names := make([]string, 0, len(nodes))
	for i, n := range nodes {
		identity := nodeIdentity(n, i)
		names = append(names, identity)
		role := n.Role.ValueString()
		if role != "server" && role != "agent" {
			diags.AddAttributeError(pathRoot("nodes"), "Invalid node role", fmt.Sprintf("Node %d role must be server or agent.", i))
		}
		if role == "server" {
			servers++
		}
		ip := n.PublicIP.ValueString()
		if net.ParseIP(ip) == nil {
			diags.AddAttributeError(pathRoot("nodes"), "Invalid public IP", fmt.Sprintf("Node %d public_ip must be a valid IP address.", i))
		}
		if other, ok := publicIPs[ip]; ok {
			diags.AddAttributeError(pathRoot("nodes"), "Duplicate public IP", fmt.Sprintf("Nodes %d and %d use the same public_ip %s.", other, i, ip))
		}
		publicIPs[ip] = i
		h := valueStringDefault(n.Hostname, "")
		if h != "" {
			if !validHostname(h) {
				diags.AddAttributeError(pathRoot("nodes"), "Invalid hostname", fmt.Sprintf("Node %d hostname %q is not valid.", i, h))
			}
			if other, ok := hostnames[h]; ok {
				diags.AddAttributeError(pathRoot("nodes"), "Duplicate hostname", fmt.Sprintf("Nodes %d and %d use hostname %q.", other, i, h))
			}
			hostnames[h] = i
		}
	}
	if servers == 0 {
		diags.AddAttributeError(pathRoot("nodes"), "No server node", "At least one node must have role = \"server\".")
	}
	if servers > 0 && servers%2 == 0 {
		diags.AddAttributeError(pathRoot("nodes"), "Even number of server nodes", fmt.Sprintf("K3s server node count must be odd for embedded etcd quorum. Got %d; use 1, 3, 5, etc.", servers))
	}
	sort.Strings(names)

	wg := expandWireGuard(ctx, plan.WireGuard)
	admin := expandAdminPeer(ctx, plan.AdminPeer)
	adminPeers, adminPeerNames := expandAdminPeers(ctx, plan.AdminPeers)
	if admin.Enabled && !wg.Enabled {
		diags.AddAttributeError(pathRoot("admin_peer"), "admin_peer requires WireGuard", "admin_peer.enabled can be true only when wireguard.enabled is true.")
	}
	if len(adminPeerNames) > 0 && !wg.Enabled {
		diags.AddAttributeError(pathRoot("admin_peers"), "admin_peers requires WireGuard", "admin_peers can be configured only when wireguard.enabled is true.")
	}
	if admin.Enabled && len(adminPeerNames) > 0 {
		diags.AddAttributeError(pathRoot("admin_peers"), "admin_peer conflicts with admin_peers", "Use either the single admin_peer shortcut or the admin_peers map, not both.")
	}
	if wg.Enabled {
		if _, _, err := net.ParseCIDR(wg.Subnet); err != nil {
			diags.AddAttributeError(pathRoot("wireguard"), "Invalid WireGuard subnet", err.Error())
		} else if _, err := assignWireGuardIPs(wg.Subnet, names, adminIPNames(admin, adminPeerNames), adminIPRequests(admin, adminPeers)); err != nil {
			diags.AddAttributeError(pathRoot("wireguard"), "Invalid WireGuard addressing", err.Error())
		}
	}
	diags.Append(validateDNS(expandDNS(ctx, plan.DNS), expandK3s(ctx, plan.K3s))...)
	diags.Append(validateSysctl(expandStringMap(ctx, plan.Sysctl))...)
	diags.Append(validateKubeletConfig(expandStringMap(ctx, plan.Kubelet), expandK3s(ctx, plan.K3s))...)
	diags.Append(validateJournald(expandJournald(ctx, plan.Journald))...)
	diags.Append(validateSSHD(expandSSHD(ctx, plan.SSHD))...)
	diags.Append(validateFail2ban(expandFail2ban(ctx, plan.Fail2ban))...)
	diags.Append(validateSSHOverWireGuard(expandSSHOverWireGuard(ctx, plan.SSHOverWG), wg, expandFirewall(ctx, plan.Firewall))...)
	if !auditPolicyUnknown(plan.AuditLog) {
		diags.Append(validateAuditLog(expandAuditLog(ctx, plan.AuditLog), expandK3s(ctx, plan.K3s))...)
	}
	addons := expandAddons(ctx, plan.Addons)
	if addons.Traefik.Mode != "default" && addons.Traefik.Mode != "disabled" && addons.Traefik.Mode != "install" {
		diags.AddAttributeError(pathRoot("addons"), "Invalid Traefik mode", "addons.traefik.mode must be one of default, disabled, install.")
	}
	return diags
}

func validateConfig(cfg ClusterConfig) diag.Diagnostics {
	var diags diag.Diagnostics
	if cfg.AdminPeer.Enabled && !cfg.WireGuard.Enabled {
		diags.AddError("Invalid admin_peer", "admin_peer.enabled requires wireguard.enabled = true.")
	}
	if len(cfg.AdminPeerNames) > 0 && !cfg.WireGuard.Enabled {
		diags.AddError("Invalid admin_peers", "admin_peers requires wireguard.enabled = true.")
	}
	if cfg.AdminPeer.Enabled && len(cfg.AdminPeerNames) > 0 {
		diags.AddError("Invalid admin peer configuration", "Use either admin_peer or admin_peers, not both.")
	}
	if cfg.Firewall.Enabled && cfg.Firewall.Backend != "ufw" {
		diags.AddError("Unsupported firewall backend", "Only backend = \"ufw\" is implemented.")
	}
	if cfg.Firewall.Enabled && cfg.Firewall.AllowKubeAPI && len(cfg.Firewall.AdminCIDRs) == 0 {
		diags.AddWarning("Kubernetes API exposed publicly", "firewall.allow_kube_api is true and admin_cidrs is empty, so 6443/tcp will be allowed from 0.0.0.0/0.")
	}
	nodes := make([]NodeConfig, 0, len(cfg.NodeNames))
	for _, key := range cfg.NodeNames {
		nodes = append(nodes, cfg.Nodes[key])
	}
	diags.Append(validateSSHDAccess(cfg.SSHD, nodes)...)
	return diags
}

// validateSSHDAccess rejects sshd settings that would lock the provider out of a node.
func validateSSHDAccess(s SSHDConfig, nodes []NodeConfig) diag.Diagnostics {
	var diags diag.Diagnostics
	if !s.Enabled {
		return diags
	}
	for _, n := range nodes {
		usesKey := n.SSH.PrivateKey != "" || n.SSH.PrivateKeyPath != ""
		if !s.PasswordAuthentication && !usesKey {
			diags.AddAttributeError(pathRoot("sshd"), "sshd would lock out the provider", fmt.Sprintf("Node %s connects with ssh_password, but sshd.password_authentication is false. Configure an SSH key first.", n.Name))
		}
		if n.SSH.User == "root" && (s.PermitRootLogin == "no" || s.PermitRootLogin == "forced-commands-only") {
			diags.AddAttributeError(pathRoot("sshd"), "sshd would lock out the provider", fmt.Sprintf("Node %s connects as root, but sshd.permit_root_login is %q.", n.Name, s.PermitRootLogin))
		}
		if n.SSH.User == "root" && s.PermitRootLogin == "prohibit-password" && !usesKey {
			diags.AddAttributeError(pathRoot("sshd"), "sshd would lock out the provider", fmt.Sprintf("Node %s logs in as root with a password, which permit_root_login = \"prohibit-password\" refuses.", n.Name))
		}
	}
	return diags
}

// planSSHDAccess checks lockouts at plan time; an unknown key counts as a key.
func planSSHDAccess(ctx context.Context, plan ClusterResourceModel, provider ProviderConfig) diag.Diagnostics {
	var diags diag.Diagnostics
	s := expandSSHD(ctx, plan.SSHD)
	if !s.Enabled || provider.SSHUser == "" || plan.Nodes.IsUnknown() {
		return diags
	}
	var models []NodeModel
	diags.Append(plan.Nodes.ElementsAs(ctx, &models, false)...)
	if diags.HasError() {
		return diags
	}
	nodes := make([]NodeConfig, 0, len(models))
	for i, m := range models {
		ssh := nodeSSHConfig(m, provider)
		if m.SSHPrivateKey.IsUnknown() || m.SSHPrivateKeyPath.IsUnknown() {
			ssh.PrivateKey = "unknown"
		}
		if m.SSHUser.IsUnknown() {
			ssh.User = ""
		}
		nodes = append(nodes, NodeConfig{Name: nodeIdentity(m, i), SSH: ssh})
	}
	return validateSSHDAccess(s, nodes)
}

var validPermitRootLogin = map[string]bool{"yes": true, "prohibit-password": true, "forced-commands-only": true, "no": true}

func validateSSHD(s SSHDConfig) diag.Diagnostics {
	var diags diag.Diagnostics
	if !s.Enabled {
		return diags
	}
	if !validPermitRootLogin[s.PermitRootLogin] {
		diags.AddAttributeError(pathRoot("sshd"), "Invalid sshd.permit_root_login", fmt.Sprintf("%q must be yes, prohibit-password, forced-commands-only or no.", s.PermitRootLogin))
	}
	if s.MaxAuthTries < 1 || s.MaxAuthTries > 20 {
		diags.AddAttributeError(pathRoot("sshd"), "Invalid sshd.max_auth_tries", "max_auth_tries must be between 1 and 20.")
	}
	return diags
}

func validateSSHOverWireGuard(s SSHOverWireGuardConfig, wg WireGuardConfig, fw FirewallConfig) diag.Diagnostics {
	var diags diag.Diagnostics
	if s.Enabled && !wg.Enabled {
		diags.AddAttributeError(pathRoot("ssh_over_wireguard"), "ssh_over_wireguard requires WireGuard", "Set wireguard.enabled = true or remove ssh_over_wireguard.")
	}
	if s.Enabled && (s.Port < 1 || s.Port > 65535) {
		diags.AddAttributeError(pathRoot("ssh_over_wireguard"), "Invalid ssh_over_wireguard.port", "port must be between 1 and 65535.")
	}
	if fw.Enabled && len(fw.SSHAllowedCIDRs) == 0 && !s.Enabled {
		diags.AddAttributeError(pathRoot("firewall"), "Empty ssh_allowed_cidrs needs ssh_over_wireguard", "firewall.ssh_allowed_cidrs = [] closes public SSH; set ssh_over_wireguard so the provider can still reach the nodes.")
	}
	return diags
}

var fail2banDurationPattern = regexp.MustCompile(`^[0-9]+(s|m|h|d|w|mo|y)?$`)

func validateFail2ban(f Fail2banConfig) diag.Diagnostics {
	var diags diag.Diagnostics
	if !f.Enabled {
		return diags
	}
	if f.MaxRetry < 1 {
		diags.AddAttributeError(pathRoot("fail2ban"), "Invalid fail2ban.maxretry", "maxretry must be at least 1.")
	}
	for name, value := range map[string]string{"findtime": f.FindTime, "bantime": f.BanTime, "bantime_max": f.BanTimeMax} {
		if !fail2banDurationPattern.MatchString(value) {
			diags.AddAttributeError(pathRoot("fail2ban"), "Invalid fail2ban."+name, fmt.Sprintf("%q must be a duration such as 600, 10m, 1h or 1w.", value))
		}
	}
	for _, cidr := range f.IgnoreCIDRs {
		if _, _, err := net.ParseCIDR(cidr); err != nil && net.ParseIP(cidr) == nil {
			diags.AddAttributeError(pathRoot("fail2ban"), "Invalid fail2ban.ignore_cidrs entry", fmt.Sprintf("%q must be an IP address or CIDR.", cidr))
		}
	}
	return diags
}

func validateDNS(dns DNSConfig, k3s K3sConfig) diag.Diagnostics {
	var diags diag.Diagnostics
	if !dns.Enabled {
		return diags
	}
	if len(dns.Nameservers) > maxNameservers {
		diags.AddAttributeError(pathRoot("dns"), "Too many nameservers", fmt.Sprintf("dns.nameservers accepts at most %d entries; glibc ignores the rest.", maxNameservers))
	}
	for _, ns := range dns.Nameservers {
		ip := net.ParseIP(ns)
		if ip == nil || ip.IsLoopback() || ip.IsUnspecified() {
			diags.AddAttributeError(pathRoot("dns"), "Invalid nameserver", fmt.Sprintf("%q must be a non-loopback IP address reachable from pods.", ns))
		}
	}
	for _, domain := range dns.SearchDomains {
		if !validHostname(domain) {
			diags.AddAttributeError(pathRoot("dns"), "Invalid search domain", fmt.Sprintf("%q is not a valid domain name.", domain))
		}
	}
	for _, arg := range append(append([]string{}, k3s.ExtraServerArgs...), k3s.ExtraAgentArgs...) {
		if strings.HasPrefix(strings.TrimPrefix(strings.TrimSpace(arg), "--"), "resolv-conf") {
			diags.AddAttributeError(pathRoot("dns"), "dns conflicts with resolv-conf", "Remove resolv-conf from k3s extra args; the dns block sets it.")
			break
		}
	}
	return diags
}

var sysctlKeyPattern = regexp.MustCompile(`^[a-zA-Z0-9_]+([./][a-zA-Z0-9_-]+)+$`)

func validateSysctl(values map[string]string) diag.Diagnostics {
	var diags diag.Diagnostics
	for key, value := range values {
		if !sysctlKeyPattern.MatchString(key) {
			diags.AddAttributeError(pathRoot("sysctl"), "Invalid sysctl key", fmt.Sprintf("%q is not a valid sysctl key.", key))
		}
		if strings.TrimSpace(value) == "" || strings.ContainsAny(value, "\n\r#") {
			diags.AddAttributeError(pathRoot("sysctl"), "Invalid sysctl value", fmt.Sprintf("Value for %q must be non-empty, on one line and without '#'.", key))
		}
	}
	return diags
}

var (
	kubeletKeyPattern    = regexp.MustCompile(`^[a-z][a-zA-Z0-9]*$`)
	journaldSizePattern  = regexp.MustCompile(`^[0-9]+(\.[0-9]+)?[KMGTPE]?$`)
	reservedKubeletField = map[string]bool{"apiVersion": true, "kind": true}
)

func validateKubeletConfig(values map[string]string, k3s K3sConfig) diag.Diagnostics {
	var diags diag.Diagnostics
	for key, value := range values {
		if !kubeletKeyPattern.MatchString(key) || reservedKubeletField[key] {
			diags.AddAttributeError(pathRoot("kubelet_config"), "Invalid kubelet_config key", fmt.Sprintf("%q must be a top-level KubeletConfiguration field such as imageGCHighThresholdPercent.", key))
		}
		if strings.TrimSpace(value) == "" || strings.ContainsAny(value, "\n\r") {
			diags.AddAttributeError(pathRoot("kubelet_config"), "Invalid kubelet_config value", fmt.Sprintf("Value for %q must be non-empty and on one line.", key))
		}
	}
	if len(values) == 0 {
		return diags
	}
	// Kubelet flags override config files, so the same setting in both is silently ignored.
	for _, arg := range append(append([]string{}, k3s.ExtraServerArgs...), k3s.ExtraAgentArgs...) {
		if strings.HasPrefix(strings.TrimPrefix(strings.TrimSpace(arg), "--"), "kubelet-arg") {
			diags.AddAttributeWarning(pathRoot("kubelet_config"), "kubelet_config mixed with kubelet-arg", "Settings passed with kubelet-arg take precedence over kubelet_config.")
			break
		}
	}
	return diags
}

func validateJournald(j JournaldConfig) diag.Diagnostics {
	var diags diag.Diagnostics
	if j.SystemMaxUse != "" && !journaldSizePattern.MatchString(j.SystemMaxUse) {
		diags.AddAttributeError(pathRoot("journald"), "Invalid journald.system_max_use", fmt.Sprintf("%q must be a size such as 512M or 1G.", j.SystemMaxUse))
	}
	return diags
}

func adminIPNames(admin AdminPeerConfig, adminPeerNames []string) []string {
	names := make([]string, 0, len(adminPeerNames)+1)
	if admin.Enabled {
		names = append(names, legacyAdminPeerKey)
	}
	names = append(names, adminPeerNames...)
	return names
}

func adminIPRequests(admin AdminPeerConfig, adminPeers map[string]AdminPeerConfig) map[string]string {
	out := map[string]string{}
	if admin.Enabled {
		out[legacyAdminPeerKey] = admin.WGIP
	}
	for name, peer := range adminPeers {
		out[name] = peer.WGIP
	}
	return out
}

var hostnamePattern = regexp.MustCompile(`^[a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?(\.[a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?)*$`)

func validHostname(v string) bool {
	return len(v) <= 253 && hostnamePattern.MatchString(v)
}
