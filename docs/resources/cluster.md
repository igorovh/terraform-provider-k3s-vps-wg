---
page_title: "Resource: vpsk3s_cluster"
subcategory: "Cluster"
---

# vpsk3s_cluster

Creates and manages a K3s cluster on existing VPS nodes.

## Minimal Usage

```hcl
resource "vpsk3s_cluster" "test" {
  name = "test"

  nodes = [
    { public_ip = "203.0.113.10", role = "server", hostname = "k3s-1" },
    { public_ip = "203.0.113.11", role = "server", hostname = "k3s-2" },
    { public_ip = "203.0.113.12", role = "server", hostname = "k3s-3" },
  ]
}
```

## Arguments

- `name` is required.
- `nodes` is required. Stable identity is `hostname` when set, otherwise `public_ip`; this drives WireGuard IP assignment.
- `wireguard` is optional and enabled by default.
- `k3s` is optional.
- `firewall` is optional and disabled by default.
- `addons` is optional.
- `admin_peer` is optional and requires WireGuard.
- `admin_peers` is optional and is intended for multiple developer or pipeline WireGuard peers.
- `dns` is optional. When set, K3s uses a provider-managed `resolv.conf`.
- `sysctl` is optional and sets kernel parameters on every node.
- `kubelet_config` is optional and sets kubelet configuration fields on every node.
- `journald` is optional and limits the systemd journal on every node.
- `sshd` is optional and hardens sshd on every node.
- `fail2ban` is optional and bans IPs that fail SSH logins on every node.
- `ssh_over_wireguard` is optional and makes the provider connect over WireGuard, so public SSH can be closed.
- `audit_log` is optional and writes a Kubernetes API audit log on every server node.

## Node Object

```hcl
nodes = [
  {
    public_ip            = "203.0.113.10"
    role                 = "server"
    hostname             = "k3s-1"
    ssh_user             = "root"
    ssh_port             = 22
    ssh_password         = null
    ssh_private_key      = null
    ssh_private_key_path = null
  }
]
```

`role` must be `server` or `agent`. At least one server is required, and the number of servers must be odd.

### Server Vs Agent

`server` nodes run the Kubernetes control plane: API server, scheduler, controller manager, and embedded etcd for HA clusters.

`agent` nodes are workers. They run application pods but do not run the Kubernetes control plane or embedded etcd.

Use one `server` for a simple test cluster. Use three `server` nodes for a highly available control plane. Add `agent` nodes when you want additional worker capacity without adding more control-plane members.

The provider rejects an even number of `server` nodes because embedded etcd depends on quorum. Use `1`, `3`, `5`, etc.

## WireGuard

```hcl
wireguard = {
  enabled   = true
  interface = "wg0"
  subnet    = "10.10.0.0/24"
  port      = 51820
  mtu       = 1420
}
```

When enabled, each node receives an automatically assigned stable WireGuard IP. K3s uses WireGuard IPs for node traffic and kubeconfig points at the first server's WireGuard IP.

## K3s

```hcl
k3s = {
  channel               = "stable"
  cluster_cidr          = "10.42.0.0/16"
  service_cidr          = "10.43.0.0/16"
  disable_components    = ["servicelb"]
  write_kubeconfig_mode = "0644"
  install_open_iscsi    = true
  install_nfs_common    = true
  extra_server_args     = []
  extra_agent_args      = []
}
```

K3s config is written to `/etc/rancher/k3s/config.yaml` with mode `0600`.

`token` (optional, sensitive) sets the join token used by every node. Without it the provider
generates one and keeps it in state as `k3s_token`. To rotate the token of a running cluster:

1. Run `k3s token rotate --new-token <new>` on one server.
2. Set `k3s.token = "<new>"` and apply. Every node gets the new token and restarts K3s.

Applying a new `token` without step 1 breaks servers: they cannot decrypt the datastore bootstrap
data with the new token and fail to start. The plan shows a warning when `token` differs from
the token in state. Etcd snapshots taken before the rotation still need the old token to restore.

## DNS

Some VPS images add a `search` domain to the host network config, for example through cloud-init and netplan. K3s copies the host `resolv.conf` into CoreDNS and into pods with `dnsPolicy: Default`, and pods use `ndots:5`. If that domain has wildcard DNS, lookups of external names such as `s3.example.com` can resolve to the wrong host.

```hcl
dns = {
  nameservers    = []
  search_domains = []
}
```

Setting `dns` (even `dns = {}`) makes the provider write `/etc/vpsk3s/resolv.conf` on every node and set `resolv-conf` in the K3s config:

- `nameservers`: up to 3 IP addresses. When empty, the provider reads the node's upstream nameservers from `/run/systemd/resolve/resolv.conf` (or `/etc/resolv.conf`) and skips loopback addresses such as the `127.0.0.53` stub.
- `search_domains`: search domains for CoreDNS and `dnsPolicy: Default` pods. Default: none, so host search domains are ignored.

The file is refreshed on every apply and K3s does not restart when only the file changes. Adding or removing the `dns` block changes `config.yaml`, so K3s restarts once on each node. Running pods keep their old `resolv.conf` until they are recreated. Do not also pass `resolv-conf` in `extra_server_args` or `extra_agent_args`.

The provider does not change the host's own resolver. To stop cloud-init from writing the network config again, disable it on the host (`network: {config: disabled}` in `/etc/cloud/cloud.cfg.d/`).

## Sysctl

```hcl
sysctl = {
  "net.mptcp.enabled" = "0"
}
```

Values are written to `/etc/sysctl.d/90-vpsk3s.conf` and applied with `sysctl -p` on every apply, so they also persist across reboots. An unknown key fails the apply. Removing the map deletes the file, but the current runtime values stay until the next reboot.

## Kubelet

```hcl
kubelet_config = {
  imageGCHighThresholdPercent = "70"
  imageGCLowThresholdPercent  = "60"
  imageMaximumGCAge           = "168h"
}
```

Keys are top-level [KubeletConfiguration](https://kubernetes.io/docs/reference/config-api/kubelet-config.v1beta1/) fields. They are written to `/var/lib/rancher/k3s/agent/etc/kubelet.conf.d/50-vpsk3s.conf`, the K3s kubelet drop-in directory (K3s v1.32 and newer). Integers and `true`/`false` are written as YAML scalars and everything else as a quoted string, so nested fields such as `evictionHard` are not supported.

The example keeps disk usage below an 80% alert: the default image GC starts at 85% and keeps every unused image until then, so images from old deployments fill the disk. `imageMaximumGCAge` also removes images that no container used for 7 days.

Changing or removing the map restarts K3s on each node in turn; see [K3s restarts](#k3s-restarts). Kubelet flags passed with `kubelet-arg` take precedence over these fields.

## Audit Log

```hcl
audit_log = {
  policy       = file("${path.module}/audit-policy.yaml")
  max_age_days = 14
  max_backups  = 3
  max_size_mb  = 50
}
```

Writes the [audit policy](https://kubernetes.io/docs/tasks/debug/debug-cluster/audit/) to `/etc/vpsk3s/audit-policy.yaml` on every server node and the audit log to `/var/log/kubernetes/audit/audit.log`. Each server logs only the requests it handled itself, so collect the file from all of them. Only root can read it.

The plan rejects unknown fields and levels in the policy. Rules above the level `Metadata` can write Secret values and tokens to the log.

Adding, changing or removing the block restarts K3s on the servers; see [K3s restarts](#k3s-restarts). It cannot be combined with `kube-apiserver-arg` in `k3s.extra_server_args`.

## K3s Restarts

A change of `config.yaml`, `kubelet_config` or `audit_log` restarts K3s on one node at a time. Containers keep running. On a server the provider then waits up to 5 minutes until its API server answers `/readyz` and the node is Ready.

If K3s does not come back, the provider restores the previous files, restarts K3s again and stops the apply, so the other nodes keep the old config.

## Journald

```hcl
journald = {
  system_max_use = "1G"
}
```

Writes `SystemMaxUse` to `/etc/systemd/journald.conf.d/90-vpsk3s.conf` and restarts `systemd-journald` when the file changes. Without a limit journald keeps up to 10% of the filesystem, capped at 4G. Removing the block deletes the file.

## SSHD

```hcl
sshd = {
  password_authentication = false               # also sets KbdInteractiveAuthentication no
  permit_root_login       = "prohibit-password" # yes, prohibit-password, forced-commands-only or no
  max_auth_tries          = 3
  x11_forwarding          = false
}
```

`sshd = {}` applies the values above. They are written to `/etc/ssh/sshd_config.d/10-vpsk3s.conf`; sshd uses the first value it reads and Debian and Ubuntu include this directory at the top of `sshd_config`, so the file wins over the image defaults.

When the file changes, the provider runs `sshd -t`, checks with `sshd -T` that sshd uses the new values, reloads sshd and opens a new SSH connection to the node. If any step fails, it restores the previous file and stops the apply. Running sessions survive the reload.

The plan is rejected when the settings would lock the provider out: `password_authentication = false` for a node that connects with `ssh_password`, or `permit_root_login = "no"` while `ssh_user = "root"`. Removing the block deletes the file and restores the image defaults.

## Fail2ban

```hcl
fail2ban = {
  maxretry          = 5
  findtime          = "10m"
  bantime           = "1h"
  bantime_increment = true # repeat offenders get longer bans
  bantime_max       = "1w"
  ignore_cidrs      = []
}
```

Installs `fail2ban` and `python3-systemd` and writes an `sshd` jail to `/etc/fail2ban/jail.d/90-vpsk3s.local`. The jail reads the systemd journal and also matches `sshd-session`, the process OpenSSH 9.8+ logs from; the Debian default jail matches only `sshd` and misses those failures. Bans use `iptables-multiport`, because the Debian default `nftables` action needs the `nft` binary, which many images lack. The jail bans the ports sshd listens on, read from `sshd -T`, because `ssh_port` can be a forwarded port. The provider never enables `nftables.service`: its start runs `flush ruleset`, which would remove the UFW and K3s rules.

`ignoreip` always contains localhost, the WireGuard subnet, every node's `public_ip` and `firewall.admin_cidrs`, plus `ignore_cidrs`. fail2ban restarts when the jail changes and after a UFW reset, and restores active bans from its database. `enabled = false` or removing the block deletes the jail and stops fail2ban; the package stays installed.

## Firewall

```hcl
firewall = {
  enabled           = true
  backend           = "ufw"
  ssh_allowed_cidrs = ["198.51.100.10/32"]
  admin_cidrs       = []
  allow_http        = true
  allow_https       = true
  allow_kube_api    = false
  extra_tcp_ports   = []
  extra_udp_ports   = []
}
```

Only UFW is implemented. Be careful not to block SSH. Leaving `ssh_allowed_cidrs` unset allows SSH from `0.0.0.0/0`; `ssh_allowed_cidrs = []` adds no public SSH rule and requires `ssh_over_wireguard`.

## SSH Over WireGuard

```hcl
ssh_over_wireguard = {
  port = 22 # sshd port behind the WireGuard IP
}

firewall = {
  enabled           = true
  ssh_allowed_cidrs = [] # no public SSH; UFW already allows everything on the WireGuard interface
}
```

The provider connects to each node's WireGuard IP and `ssh_over_wireguard.port`, and falls back to `public_ip` and the node `ssh_port` when that fails, so a new node is bootstrapped over its public address. The machine running Terraform must be a WireGuard peer of every node: use an `admin_peers` config and refresh it after adding a node, since a config created earlier has no peer for the new node.

Before the firewall step closes public SSH, the provider connects to every node over WireGuard without the fallback and stops the apply if one is unreachable, so public SSH stays open until WireGuard access works.

## Addons

Traefik modes:

- `default`: leave K3s packaged Traefik unchanged.
- `disabled`: add `traefik` to K3s disabled components.
- `install`: disable packaged Traefik and install Traefik through Helm.

Longhorn is disabled by default. If enabled and no storage classes are provided, two storage classes are created: `longhorn-critical-r2` and `longhorn-cheap-r1`.

## Admin Peer

```hcl
admin_peer = {
  enabled = true
  name    = "admin-laptop"
}
```

The generated `admin_wireguard_config` output is sensitive. The provider does not install anything on the admin machine.

## Multiple Admin Peers

Use `admin_peers` for teams and automation:

```hcl
admin_peers = {
  igor = {
    public_key = "IGOR_WIREGUARD_PUBLIC_KEY"
    wg_ip      = "10.10.0.250"
  }

  ania = {
    public_key = "ANIA_WIREGUARD_PUBLIC_KEY"
    wg_ip      = "10.10.0.251"
  }

  pipeline = {
    public_key = var.pipeline_wireguard_public_key
    wg_ip      = "10.10.0.254"
  }
}
```

If `public_key` is set, the provider adds the peer to all VPS WireGuard configs but never stores the peer private key. Each developer or pipeline should keep its private key locally or in CI secrets.

If `public_key` is omitted, the provider generates a keypair and returns a ready client config in:

```hcl
vpsk3s_cluster.example.admin_wireguard_configs["peer-name"]
```

Do not configure `admin_peer` and `admin_peers` at the same time. Use `admin_peer` only as a simple single-user shortcut.

## Computed Attributes

- `kubeconfig` sensitive string.
- `server_url`.
- `nodes` computed fields: `name`, `private_ip`, `wireguard_public_key`, `status`.
- `admin_wireguard_config` sensitive string.
- `admin_wireguard_configs` sensitive map for generated `admin_peers` configs.
- `wireguard_enabled`.
- `firewall_enabled`.
- `addons_status`.

Internal sensitive attributes are stored in state for idempotency: `k3s_token`, `wireguard_private_keys`, and admin WireGuard keys.
