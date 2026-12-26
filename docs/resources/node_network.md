# Node network resource

This resource manages a host network interface on a Proxmox VE node using `/nodes/{node}/network`. Supported interface types include Linux bridges, Linux bonds, VLAN interfaces, and Open vSwitch interfaces. For VM or LXC guest NICs, use the `network` block in `proxmox_vm_qemu` or `proxmox_lxc` instead.

## Example usage

```hcl
resource "proxmox_node_network" "vmbr0" {
  node         = "pve1"
  iface        = "vmbr0"
  type         = "bridge"
  cidr         = "192.168.1.10/24"
  gateway      = "192.168.1.1"
  bridge_ports = "eno1"
  autostart    = true
  comments     = "managed by terraform"
}
```

You can configure IPv4 with either `cidr` or `address` + `netmask` (dotted-quad format such as `"255.255.255.0"`), and IPv6 with either `cidr6` or `address6` + `netmask6`. Both representations are mutually exclusive per address family; the non-configured sibling attributes are computed from the node response.

## Pending changes and `apply`

Proxmox VE stages node network changes in `/etc/network/interfaces.new`. Creating or updating an interface does not activate those changes on the host until an explicit apply runs `ifreload -a` via `PUT /nodes/{node}/network`. Until you apply pending changes, the running kernel interfaces differ from the staged configuration, and the Proxmox web UI shows a "Pending changes" banner.

The `apply` argument (default `true`) controls this behavior:

- **`apply = true` (default).** Every create and update activates pending network changes on the node right away. State matches the running host configuration after `terraform apply`, at the cost of running `ifreload` for each resource change.
- **`apply = false`.** Create and update write only to the pending configuration on the node. Use this mode to stage multiple interfaces together, such as a bond and a bridge on top of that bond. Activate the staged changes once by setting `apply = true` on the final resource in the dependency chain, by running `pvesh set /nodes/<node>/network`, or by applying in the Proxmox web UI.

**Deleting a resource always applies.** Even when `apply = false`, destroying a `proxmox_node_network` resource activates the removal on the node so the deleted interface does not stay active outside Terraform state.

```hcl
# Stage a bond without reloading the network stack yet.
resource "proxmox_node_network" "bond0" {
  node      = "pve1"
  iface     = "bond0"
  type      = "bond"
  slaves    = "eth0 eth1"
  bond_mode = "active-backup"
  apply     = false
}

# Activate both the bond and the bridge in a single reload.
resource "proxmox_node_network" "vmbr0" {
  node         = "pve1"
  iface        = "vmbr0"
  type         = "bridge"
  bridge_ports = "bond0"
  depends_on   = [proxmox_node_network.bond0]
}
```

## Known limitations

- **Node-wide apply scope.** `PUT /nodes/{node}/network` applies every pending change in `/etc/network/interfaces.new` on the node, not just the interface being modified. Avoid concurrent applies on the same node, and chain dependent resources with `apply = false` and `depends_on`.
- **VLAN interface naming.** When a `vlan` interface is named `vlan<N>` (for example `vlan99`) or `<parent>.<N>` (for example `vmbr0.99`), Proxmox VE derives `vlan-id` from `<N>`. Keep `vlan_id` equal to `<N>` to avoid drift.
- **`netmask6` value `0`.** Proxmox VE accepts `netmask6` values from `0` to `128`, treats `0` as unset, and defaults an `address6` without a prefix length to `/128`. Terraform also treats `0` as unset to avoid perpetual plan diffs.
- **`bridge_vlan_aware` when omitted.** Because Proxmox VE defaults vary across network stacks, `bridge_vlan_aware` is optional and computed. When omitted, Terraform adopts the value reported by the node. Setting `bridge_vlan_aware = false` explicitly keeps it disabled on create and clears it via `delete=bridge_vlan_aware` on update.

## Argument reference

- `node` (Required, Forces new resource): The Proxmox node name.
- `iface` (Required, Forces new resource): The interface name, for example `vmbr0`, `bond0`, or `eth0.100`. Bond interfaces (`bond` and `OVSBond`) must follow the `bondN` naming convention.
- `type` (Required, Forces new resource): The interface type. Valid values are `alias`, `bond`, `bridge`, `eth`, `OVSBond`, `OVSBridge`, `OVSIntPort`, `OVSPort`, and `vlan`. Proxmox VE does not support changing the type of an existing interface.
- `apply` (Optional, default `true`): Whether to activate pending network changes on the node after create or update. See [Pending changes and `apply`](#pending-changes-and-apply).
- `address` (Optional, Computed): Static IPv4 address. Conflicts with `cidr`; requires `netmask`.
- `address6` (Optional, Computed): Static IPv6 address. Conflicts with `cidr6`.
- `netmask` (Optional, Computed): IPv4 netmask in dotted-quad format, for example `255.255.255.0`. Conflicts with `cidr`; requires `address`.
- `netmask6` (Optional, Computed): IPv6 prefix length from `0` to `128`. Conflicts with `cidr6`; requires `address6`.
- `cidr` (Optional, Computed): IPv4 address in CIDR notation, as an alternative to `address` and `netmask`. Conflicts with `address` and `netmask`.
- `cidr6` (Optional, Computed): IPv6 address in CIDR notation, as an alternative to `address6` and `netmask6`. Conflicts with `address6` and `netmask6`.
- `gateway` (Optional): Default IPv4 gateway.
- `gateway6` (Optional): Default IPv6 gateway.
- `comments` (Optional): Comment for the IPv4 configuration block.
- `comments6` (Optional): Comment for the IPv6 configuration block.
- `autostart` (Optional, default `true`): Whether to start the interface automatically on boot.
- `mtu` (Optional): Interface MTU, from `576` to `65520`.
- `bridge_ports` (Optional): Space-separated list of interfaces attached to a Linux bridge (`type = "bridge"`).
- `bridge_vlan_aware` (Optional, Computed): Whether VLAN awareness is enabled on a Linux bridge (`type = "bridge"`).
- `bond_mode` (Optional): Bonding mode for a Linux bond (`type = "bond"`), for example `active-backup`, `balance-rr`, or `802.3ad`.
- `bond_primary` (Optional): Primary interface for an `active-backup` Linux bond.
- `bond_xmit_hash_policy` (Optional): Transmit hash policy for a Linux bond, for example `layer2`, `layer2+3`, or `layer3+4`.
- `slaves` (Optional): Space-separated list of interfaces enslaved to a Linux bond (`type = "bond"`).
- `ovs_bonds` (Optional): Space-separated list of interfaces for an OVS bond (`type = "OVSBond"`).
- `ovs_bridge` (Optional): OVS bridge that an `OVSPort`, `OVSIntPort`, or `OVSBond` belongs to.
- `ovs_options` (Optional): Raw `ovs-vsctl` options for an OVS interface, for example `bond_mode=active-backup`.
- `ovs_ports` (Optional): Space-separated list of interfaces attached to an OVS bridge (`type = "OVSBridge"`).
- `ovs_tag` (Optional): VLAN tag for an OVS interface, from `1` to `4094`.
- `vlan_id` (Optional): VLAN tag for a VLAN interface (`type = "vlan"`), from `1` to `4094`.
- `vlan_raw_device` (Optional): Underlying device for a VLAN interface (`type = "vlan"`), for example `vmbr0`.

## Import

Import an existing node network interface using its `<node>/<iface>` ID:

```sh
terraform import proxmox_node_network.vmbr0 pve1/vmbr0
```

Because `apply` is a Terraform-only argument (default `true`), the first `terraform plan` after import sets `apply` to `true` in state unless ignored with `lifecycle { ignore_changes = [apply] }`.
