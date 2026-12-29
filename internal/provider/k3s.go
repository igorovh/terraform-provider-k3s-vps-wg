package provider

import (
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"os"
	"strings"
)

const k3sConfigPath = "/etc/rancher/k3s/config.yaml"

func randomSecret(size int) (string, error) {
	b := make([]byte, size)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// resolveK3sToken prefers the configured token, then the one in state; empty means generate one.
func resolveK3sToken(configured, prior string) string {
	if configured != "" {
		return configured
	}
	return prior
}

// k3sTokenRotates reports whether applying would write a different join token to running nodes.
func k3sTokenRotates(configured, prior string) bool {
	return configured != "" && prior != "" && configured != prior
}

func configureHostnameAndHosts(client *SSHClient, cfg ClusterConfig, node NodeConfig) error {
	if node.Hostname != "" {
		if _, err := client.Run("hostnamectl set-hostname " + shellQuote(node.Hostname)); err != nil {
			return err
		}
	}
	content := renderHostsBlock(cfg)
	cmd := "python3 - <<'PY'\n" +
		"from pathlib import Path\n" +
		"p = Path('/etc/hosts')\n" +
		"text = p.read_text() if p.exists() else ''\n" +
		"start = '# BEGIN vpsk3s hosts'\n" +
		"end = '# END vpsk3s hosts'\n" +
		"block = " + pythonString(content) + "\n" +
		"if start in text and end in text:\n" +
		"    before = text.split(start)[0].rstrip()\n" +
		"    after = text.split(end, 1)[1].lstrip()\n" +
		"    text = before + '\\n' + block + '\\n' + after\n" +
		"else:\n" +
		"    text = text.rstrip() + '\\n' + block + '\\n'\n" +
		"p.write_text(text)\n" +
		"PY"
	_, err := client.RunNoPipefail(cmd)
	return err
}

func renderHostsBlock(cfg ClusterConfig) string {
	var b strings.Builder
	b.WriteString("# BEGIN vpsk3s hosts\n")
	for _, key := range cfg.NodeNames {
		n := cfg.Nodes[key]
		ip := n.PublicIP
		if cfg.WireGuard.Enabled {
			ip = n.PrivateIP
		}
		fmt.Fprintf(&b, "%s %s %s\n", ip, n.Name, n.Key)
	}
	b.WriteString("# END vpsk3s hosts")
	return b.String()
}

func installK3s(client *SSHClient, cfg ClusterConfig, node NodeConfig) error {
	packages := []string{"curl", "ca-certificates"}
	if cfg.K3s.InstallOpenISCSI {
		packages = append(packages, "open-iscsi")
	}
	if cfg.K3s.InstallNFSCommon {
		packages = append(packages, "nfs-common")
	}
	if _, err := client.Run("apt-get update -y && DEBIAN_FRONTEND=noninteractive apt-get install -y " + strings.Join(packages, " ")); err != nil {
		return err
	}
	backup := backupFiles(client, map[string]os.FileMode{k3sConfigPath: 0600, kubeletConfPath: 0644, auditPolicyPath: 0644})
	// Written before the install script so the first kubelet start already uses it.
	kubeletChanged, err := syncManagedFile(client, kubeletConfPath, renderKubeletConf(cfg.KubeletConfig))
	if err != nil {
		return err
	}
	policy := ""
	if node.Role == "server" && cfg.AuditLog.Enabled {
		policy = cfg.AuditLog.Policy
	}
	policyChanged, err := syncManagedFile(client, auditPolicyPath, policy)
	if err != nil {
		return err
	}
	config := []byte(renderK3sConfig(cfg, node))
	unchanged := client.FileEquals(k3sConfigPath, config)
	// The file holds the join token; releases up to 0.1.4 wrote it world-readable.
	if !unchanged {
		if err := client.Upload(k3sConfigPath, config, 0600); err != nil {
			return err
		}
	} else if _, err := client.Run("chmod 600 " + shellQuote(k3sConfigPath)); err != nil {
		return err
	}
	service := "k3s"
	installArg := "server"
	if node.Role == "agent" {
		service = "k3s-agent"
		installArg = "agent"
	}
	if client.IsActive(service) {
		if unchanged && !kubeletChanged && !policyChanged {
			return nil
		}
		return restartK3s(client, node, service, backup)
	}
	cmd := fmt.Sprintf("curl -sfL https://get.k3s.io | INSTALL_K3S_CHANNEL=%s sh -s - %s", shellQuote(cfg.K3s.Channel), shellQuote(installArg))
	if _, err := client.Run(cmd); err != nil {
		return err
	}
	_, err = client.Run("for i in $(seq 1 60); do systemctl is-active " + shellQuote(service) + " >/dev/null 2>&1 && exit 0; sleep 5; done; systemctl status " + shellQuote(service) + " --no-pager; exit 1")
	return err
}

// restartK3s returns only when the node works again, so the next server never restarts too early.
// When K3s does not come back, it restores the previous files and stops the apply.
func restartK3s(client *SSHClient, node NodeConfig, service string, backup []fileBackup) error {
	restartErr := restartAndWait(client, node, service)
	if restartErr == nil {
		return nil
	}
	if err := restoreFiles(client, backup); err != nil {
		return fmt.Errorf("K3s on %s did not come back after the config change: %w; restoring the previous config failed too: %v", node.Name, restartErr, err)
	}
	if err := restartAndWait(client, node, service); err != nil {
		return fmt.Errorf("K3s on %s did not come back after the config change: %w; it does not start with the previous config either: %v", node.Name, restartErr, err)
	}
	return fmt.Errorf("K3s on %s did not come back after the config change, reverted to the previous config: %w", node.Name, restartErr)
}

func restartAndWait(client *SSHClient, node NodeConfig, service string) error {
	_, err := client.Run(k3sRestartCommand(node, service))
	return err
}

// The K3s unit has no start timeout, so a broken API server would block systemctl forever.
func k3sRestartCommand(node NodeConfig, service string) string {
	cmd := "timeout 300 systemctl restart " + shellQuote(service)
	if node.Role != "server" {
		return cmd
	}
	return cmd + "; for i in $(seq 1 60); do " +
		"if k3s kubectl get --raw=/readyz >/dev/null 2>&1 && " +
		"k3s kubectl wait --for=condition=Ready " + shellQuote("node/"+node.Name) + " --timeout=5s >/dev/null 2>&1; " +
		"then exit 0; fi; sleep 5; done; echo 'the API server or the node is not ready' >&2; exit 1"
}

type fileBackup struct {
	path    string
	mode    os.FileMode
	content []byte
	existed bool
}

func backupFiles(client *SSHClient, files map[string]os.FileMode) []fileBackup {
	backup := make([]fileBackup, 0, len(files))
	for path, mode := range files {
		content, err := client.Download(path)
		backup = append(backup, fileBackup{path: path, mode: mode, content: content, existed: err == nil})
	}
	return backup
}

func restoreFiles(client *SSHClient, backup []fileBackup) error {
	for _, file := range backup {
		if !file.existed {
			if _, err := client.Run("rm -f " + shellQuote(file.path)); err != nil {
				return err
			}
			continue
		}
		if err := client.Upload(file.path, file.content, file.mode); err != nil {
			return err
		}
	}
	return nil
}

func renderK3sConfig(cfg ClusterConfig, node NodeConfig) string {
	first, _ := firstServer(cfg)
	serverURL, _ := serverURLFor(cfg)
	var b strings.Builder
	if node.Role == "server" && node.Key == first.Key {
		b.WriteString("cluster-init: true\n")
	} else {
		fmt.Fprintf(&b, "server: %q\n", serverURL)
	}
	fmt.Fprintf(&b, "token: %q\n", cfg.K3sToken)
	fmt.Fprintf(&b, "node-name: %q\n", node.Name)
	if cfg.WireGuard.Enabled {
		fmt.Fprintf(&b, "node-ip: %q\n", node.PrivateIP)
		if node.Role == "server" {
			fmt.Fprintf(&b, "advertise-address: %q\n", node.PrivateIP)
		}
		fmt.Fprintf(&b, "flannel-iface: %q\n", cfg.WireGuard.Interface)
	} else {
		fmt.Fprintf(&b, "node-ip: %q\n", node.PublicIP)
		if node.Role == "server" {
			fmt.Fprintf(&b, "advertise-address: %q\n", node.PublicIP)
		}
	}
	if cfg.DNS.Enabled {
		fmt.Fprintf(&b, "resolv-conf: %q\n", k3sResolvConfPath)
	}
	if node.Role == "server" {
		fmt.Fprintf(&b, "cluster-cidr: %q\n", cfg.K3s.ClusterCIDR)
		fmt.Fprintf(&b, "service-cidr: %q\n", cfg.K3s.ServiceCIDR)
		fmt.Fprintf(&b, "write-kubeconfig-mode: %q\n", cfg.K3s.WriteKubeconfigMode)
		if len(cfg.K3s.DisableComponents) > 0 {
			b.WriteString("disable:\n")
			for _, component := range cfg.K3s.DisableComponents {
				fmt.Fprintf(&b, "  - %q\n", component)
			}
		}
		b.WriteString("tls-san:\n")
		if cfg.WireGuard.Enabled {
			fmt.Fprintf(&b, "  - %q\n", node.PrivateIP)
		} else {
			fmt.Fprintf(&b, "  - %q\n", node.PublicIP)
		}
		if node.Hostname != "" {
			fmt.Fprintf(&b, "  - %q\n", node.Hostname)
		}
		b.WriteString(renderAuditArgs(cfg.AuditLog))
		for _, arg := range cfg.K3s.ExtraServerArgs {
			appendK3sArg(&b, arg)
		}
	} else {
		for _, arg := range cfg.K3s.ExtraAgentArgs {
			appendK3sArg(&b, arg)
		}
	}
	return b.String()
}

func appendK3sArg(b *strings.Builder, arg string) {
	arg = strings.TrimSpace(strings.TrimPrefix(arg, "--"))
	if arg == "" {
		return
	}
	parts := strings.SplitN(arg, "=", 2)
	if len(parts) == 2 {
		fmt.Fprintf(b, "%s: %q\n", parts[0], parts[1])
	} else {
		fmt.Fprintf(b, "%s: true\n", parts[0])
	}
}

func fetchKubeconfig(client *SSHClient, cfg ClusterConfig) (string, error) {
	data, err := client.Download("/etc/rancher/k3s/k3s.yaml")
	if err != nil {
		return "", err
	}
	serverURL, err := serverURLFor(cfg)
	if err != nil {
		return "", err
	}
	out := strings.ReplaceAll(string(data), "https://127.0.0.1:6443", serverURL)
	out = strings.ReplaceAll(out, "https://localhost:6443", serverURL)
	return out, nil
}

func pythonString(s string) string {
	return "'''" + strings.ReplaceAll(s, "'''", "'''\"'\"'''") + "'''"
}
