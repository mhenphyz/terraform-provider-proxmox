package proxmox

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"

	pveSDK "github.com/Telmate/proxmox-api-go/proxmox"
	"github.com/Telmate/terraform-provider-proxmox/v2/proxmox/Internal/util"
	"github.com/hashicorp/go-cty/cty"
	"github.com/hashicorp/terraform-plugin-sdk/v2/diag"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/schema"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/validation"
)

const (
	schemaNodeNetworkNode               = "node"
	schemaNodeNetworkIface              = "iface"
	schemaNodeNetworkType               = "type"
	schemaNodeNetworkAddress            = "address"
	schemaNodeNetworkAddress6           = "address6"
	schemaNodeNetworkAutostart          = "autostart"
	schemaNodeNetworkBondMode           = "bond_mode"
	schemaNodeNetworkBondPrimary        = "bond_primary"
	schemaNodeNetworkBondXmitHashPolicy = "bond_xmit_hash_policy"
	schemaNodeNetworkBridgePorts        = "bridge_ports"
	schemaNodeNetworkBridgeVlanAware    = "bridge_vlan_aware"
	schemaNodeNetworkCIDR               = "cidr"
	schemaNodeNetworkCIDR6              = "cidr6"
	schemaNodeNetworkComments           = "comments"
	schemaNodeNetworkComments6          = "comments6"
	schemaNodeNetworkGateway            = "gateway"
	schemaNodeNetworkGateway6           = "gateway6"
	schemaNodeNetworkMTU                = "mtu"
	schemaNodeNetworkNetmask            = "netmask"
	schemaNodeNetworkNetmask6           = "netmask6"
	schemaNodeNetworkOVSBonds           = "ovs_bonds"
	schemaNodeNetworkOVSBridge          = "ovs_bridge"
	schemaNodeNetworkOVSOptions         = "ovs_options"
	schemaNodeNetworkOVSPorts           = "ovs_ports"
	schemaNodeNetworkOVSTag             = "ovs_tag"
	schemaNodeNetworkSlaves             = "slaves"
	schemaNodeNetworkVlanID             = "vlan_id"
	schemaNodeNetworkVlanRawDevice      = "vlan_raw_device"
	schemaNodeNetworkApply              = "apply"
)

func validateNodeNetworkStringer[T interface {
	~string
	Validate() error
}](toType func(string) T) schema.SchemaValidateDiagFunc {
	return func(i any, k cty.Path) diag.Diagnostics {
		if err := toType(i.(string)).Validate(); err != nil {
			return diag.FromErr(err)
		}
		return nil
	}
}

func validateNodeNetworkNetmask(i any, _ cty.Path) diag.Diagnostics {
	v := i.(string)
	if v == "" {
		return nil
	}
	if _, ok := ipv4NetmaskToPrefix(v); !ok {
		return diag.Errorf("invalid IPv4 netmask %q: expected dotted-quad mask such as 255.255.255.0", v)
	}
	return nil
}

// ipv4NetmaskToPrefix converts a dotted-quad IPv4 netmask (e.g. "255.255.255.0") to its prefix length (24).
// Non-contiguous masks such as "255.0.255.0" are rejected.
func ipv4NetmaskToPrefix(mask string) (int, bool) {
	ip := net.ParseIP(mask)
	if ip == nil {
		return 0, false
	}
	ip4 := ip.To4()
	if ip4 == nil {
		return 0, false
	}
	ones, bits := net.IPMask(ip4).Size()
	if bits != 32 {
		return 0, false
	}
	if ones == 0 && !ip4.Equal(net.IPv4zero) {
		return 0, false
	}
	return ones, true
}

// normalizeIPv4NetmaskForAPI converts a PVE prefix-length string ("24") back to a dotted-quad mask
// ("255.255.255.0") because PVE returns prefix lengths on GET but rejects them on PUT/POST.
func normalizeIPv4NetmaskForAPI(v string) string {
	if n, err := strconv.Atoi(v); err == nil && n >= 0 && n <= 32 {
		return net.IP(net.CIDRMask(n, 32)).String()
	}
	return v
}

func nodeNetworkNetmaskDiffSuppress(_, oldVal, newVal string, _ *schema.ResourceData) bool {
	if oldVal == newVal {
		return true
	}
	var oldPrefix, newPrefix int
	if n, err := strconv.Atoi(oldVal); err == nil && n >= 0 && n <= 32 {
		oldPrefix = n
	} else if p, ok := ipv4NetmaskToPrefix(oldVal); ok {
		oldPrefix = p
	} else {
		return false
	}
	if n, err := strconv.Atoi(newVal); err == nil && n >= 0 && n <= 32 {
		newPrefix = n
	} else if p, ok := ipv4NetmaskToPrefix(newVal); ok {
		newPrefix = p
	} else {
		return false
	}
	return oldPrefix == newPrefix
}

func rawConfigAttrIsSet(raw cty.Value, key string) bool {
	if raw.IsNull() || !raw.IsKnown() || !raw.Type().IsObjectType() {
		return false
	}
	v := raw.GetAttr(key)
	return !v.IsNull() && v.IsKnown()
}

func nodeNetworkConfigIsSet(d *schema.ResourceData, key string) bool {
	raw := d.GetRawConfig()
	if raw.IsNull() || !raw.IsKnown() || !raw.Type().IsObjectType() {
		if key == schemaNodeNetworkBridgeVlanAware {
			//lint:ignore SA1019 Fallback for unit tests constructed via schema.TestResourceDataRaw where GetRawConfig is null.
			_, ok := d.GetOkExists(key) //nolint:staticcheck
			return ok
		}
		_, ok := d.GetOk(key)
		return ok
	}
	return rawConfigAttrIsSet(raw, key)
}

func nodeNetworkCustomizeDiff(_ context.Context, d *schema.ResourceDiff, _ any) error {
	if nodeRaw, ok := d.Get(schemaNodeNetworkNode).(string); ok && nodeRaw != "" {
		if ifaceRaw, ok := d.Get(schemaNodeNetworkIface).(string); ok && ifaceRaw != "" {
			if typeRaw, ok := d.Get(schemaNodeNetworkType).(string); ok && typeRaw != "" {
				cfg := pveSDK.ConfigNetwork{
					Node:  pveSDK.NodeName(nodeRaw),
					Iface: pveSDK.NetworkInterfaceID(ifaceRaw),
					Type:  pveSDK.NetworkInterfaceType(typeRaw),
				}
				if err := cfg.Validate(); err != nil {
					return err
				}
			}
		}
	}

	raw := d.GetRawConfig()
	if raw.IsNull() || !raw.IsKnown() || !raw.Type().IsObjectType() {
		return nil
	}

	cidrInCfg := rawConfigAttrIsSet(raw, schemaNodeNetworkCIDR)
	addrInCfg := rawConfigAttrIsSet(raw, schemaNodeNetworkAddress)
	maskInCfg := rawConfigAttrIsSet(raw, schemaNodeNetworkNetmask)
	if !cidrInCfg && !addrInCfg && !maskInCfg {
		if d.Id() != "" && (d.Get(schemaNodeNetworkCIDR).(string) != "" ||
			d.Get(schemaNodeNetworkAddress).(string) != "" ||
			d.Get(schemaNodeNetworkNetmask).(string) != "") {
			if err := d.SetNewComputed(schemaNodeNetworkCIDR); err != nil {
				return err
			}
			if err := d.SetNewComputed(schemaNodeNetworkAddress); err != nil {
				return err
			}
			if err := d.SetNewComputed(schemaNodeNetworkNetmask); err != nil {
				return err
			}
		}
	} else if cidrInCfg && d.HasChange(schemaNodeNetworkCIDR) {
		if err := d.SetNewComputed(schemaNodeNetworkAddress); err != nil {
			return err
		}
		if err := d.SetNewComputed(schemaNodeNetworkNetmask); err != nil {
			return err
		}
	} else if addrInCfg || maskInCfg {
		oldMask, newMask := d.GetChange(schemaNodeNetworkNetmask)
		maskChanged := !nodeNetworkNetmaskDiffSuppress(schemaNodeNetworkNetmask, oldMask.(string), newMask.(string), nil)
		if d.HasChange(schemaNodeNetworkAddress) || maskChanged {
			if err := d.SetNewComputed(schemaNodeNetworkCIDR); err != nil {
				return err
			}
		}
	}

	cidr6InCfg := rawConfigAttrIsSet(raw, schemaNodeNetworkCIDR6)
	addr6InCfg := rawConfigAttrIsSet(raw, schemaNodeNetworkAddress6)
	mask6InCfg := rawConfigAttrIsSet(raw, schemaNodeNetworkNetmask6)
	if !cidr6InCfg && !addr6InCfg && !mask6InCfg {
		if d.Id() != "" && (d.Get(schemaNodeNetworkCIDR6).(string) != "" ||
			d.Get(schemaNodeNetworkAddress6).(string) != "" ||
			d.Get(schemaNodeNetworkNetmask6).(int) != 0) {
			if err := d.SetNewComputed(schemaNodeNetworkCIDR6); err != nil {
				return err
			}
			if err := d.SetNewComputed(schemaNodeNetworkAddress6); err != nil {
				return err
			}
			if err := d.SetNewComputed(schemaNodeNetworkNetmask6); err != nil {
				return err
			}
		}
	} else if cidr6InCfg && d.HasChange(schemaNodeNetworkCIDR6) {
		if err := d.SetNewComputed(schemaNodeNetworkAddress6); err != nil {
			return err
		}
		if err := d.SetNewComputed(schemaNodeNetworkNetmask6); err != nil {
			return err
		}
	} else if (addr6InCfg || mask6InCfg) && (d.HasChange(schemaNodeNetworkAddress6) || d.HasChange(schemaNodeNetworkNetmask6)) {
		if err := d.SetNewComputed(schemaNodeNetworkCIDR6); err != nil {
			return err
		}
	}

	return nil
}

func resourceNodeNetwork() *schema.Resource {
	return &schema.Resource{
		CreateContext: resourceNodeNetworkCreate,
		ReadContext:   resourceNodeNetworkRead,
		UpdateContext: resourceNodeNetworkUpdate,
		DeleteContext: resourceNodeNetworkDelete,
		CustomizeDiff: nodeNetworkCustomizeDiff,
		Importer: &schema.ResourceImporter{
			StateContext: schema.ImportStatePassthroughContext,
		},
		Timeouts: resourceTimeouts(),

		Schema: map[string]*schema.Schema{
			schemaNodeNetworkNode: {
				Type:             schema.TypeString,
				Required:         true,
				ForceNew:         true,
				Description:      "The node to manage the network interface on.",
				ValidateDiagFunc: validateNodeNetworkStringer(func(v string) pveSDK.NodeName { return pveSDK.NodeName(v) }),
			},
			schemaNodeNetworkIface: {
				Type:             schema.TypeString,
				Required:         true,
				ForceNew:         true,
				Description:      "The name of the network interface, e.g. vmbr0, bond0, eth0.1.",
				ValidateDiagFunc: validateNodeNetworkStringer(func(v string) pveSDK.NetworkInterfaceID { return pveSDK.NetworkInterfaceID(v) }),
			},
			schemaNodeNetworkType: {
				Type:     schema.TypeString,
				Required: true,
				// PVE does not support changing the type of an existing interface.
				ForceNew:         true,
				Description:      "One of: alias, bond, bridge, eth, OVSBond, OVSBridge, OVSIntPort, OVSPort, vlan.",
				ValidateDiagFunc: validateNodeNetworkStringer(func(v string) pveSDK.NetworkInterfaceType { return pveSDK.NetworkInterfaceType(v) }),
			},
			schemaNodeNetworkAddress: {
				Type:             schema.TypeString,
				Optional:         true,
				Computed:         true,
				ConflictsWith:    []string{schemaNodeNetworkCIDR},
				RequiredWith:     []string{schemaNodeNetworkNetmask},
				Description:      "IPv4 address.",
				ValidateDiagFunc: validateNodeNetworkStringer(func(v string) pveSDK.IPv4Address { return pveSDK.IPv4Address(v) }),
			},
			schemaNodeNetworkAddress6: {
				Type:             schema.TypeString,
				Optional:         true,
				Computed:         true,
				ConflictsWith:    []string{schemaNodeNetworkCIDR6},
				Description:      "IPv6 address.",
				ValidateDiagFunc: validateNodeNetworkStringer(func(v string) pveSDK.IPv6Address { return pveSDK.IPv6Address(v) }),
			},
			schemaNodeNetworkAutostart: {
				Type:        schema.TypeBool,
				Optional:    true,
				Default:     true,
				Description: "Automatically start interface on boot.",
			},
			schemaNodeNetworkBondMode: {
				Type:        schema.TypeString,
				Optional:    true,
				Description: "Bonding mode, e.g. active-backup, balance-rr, 802.3ad. Only used when type is bond.",
			},
			schemaNodeNetworkBondPrimary: {
				Type:        schema.TypeString,
				Optional:    true,
				Description: "Primary interface for active-backup bond. Only used when type is bond.",
			},
			schemaNodeNetworkBondXmitHashPolicy: {
				Type:        schema.TypeString,
				Optional:    true,
				Description: "Transmit hash policy for bond, e.g. layer2, layer2+3, layer3+4. Only used when type is bond.",
			},
			schemaNodeNetworkBridgePorts: {
				Type:        schema.TypeString,
				Optional:    true,
				Description: "Space separated list of interfaces attached to the bridge. Only used when type is bridge.",
			},
			schemaNodeNetworkBridgeVlanAware: {
				Type:        schema.TypeBool,
				Optional:    true,
				Computed:    true,
				Description: "Enable VLAN awareness on the bridge. Only used when type is bridge.",
			},
			schemaNodeNetworkCIDR: {
				Type:             schema.TypeString,
				Optional:         true,
				Computed:         true,
				ConflictsWith:    []string{schemaNodeNetworkAddress, schemaNodeNetworkNetmask},
				Description:      "IPv4 CIDR, e.g. 192.168.1.10/24.",
				ValidateDiagFunc: validateNodeNetworkStringer(func(v string) pveSDK.IPv4CIDR { return pveSDK.IPv4CIDR(v) }),
			},
			schemaNodeNetworkCIDR6: {
				Type:             schema.TypeString,
				Optional:         true,
				Computed:         true,
				ConflictsWith:    []string{schemaNodeNetworkAddress6, schemaNodeNetworkNetmask6},
				Description:      "IPv6 CIDR.",
				ValidateDiagFunc: validateNodeNetworkStringer(func(v string) pveSDK.IPv6CIDR { return pveSDK.IPv6CIDR(v) }),
			},
			schemaNodeNetworkComments: {
				Type:        schema.TypeString,
				Optional:    true,
				Description: "Comment for the IPv4 configuration.",
			},
			schemaNodeNetworkComments6: {
				Type:        schema.TypeString,
				Optional:    true,
				Description: "Comment for the IPv6 configuration.",
			},
			schemaNodeNetworkGateway: {
				Type:             schema.TypeString,
				Optional:         true,
				Description:      "IPv4 gateway.",
				ValidateDiagFunc: validateNodeNetworkStringer(func(v string) pveSDK.IPv4Address { return pveSDK.IPv4Address(v) }),
			},
			schemaNodeNetworkGateway6: {
				Type:             schema.TypeString,
				Optional:         true,
				Description:      "IPv6 gateway.",
				ValidateDiagFunc: validateNodeNetworkStringer(func(v string) pveSDK.IPv6Address { return pveSDK.IPv6Address(v) }),
			},
			schemaNodeNetworkMTU: {
				Type:             schema.TypeInt,
				Optional:         true,
				Description:      "MTU, between 576 and 65520.",
				ValidateDiagFunc: validation.ToDiagFunc(validation.IntBetween(576, 65520)),
			},
			schemaNodeNetworkNetmask: {
				Type:             schema.TypeString,
				Optional:         true,
				Computed:         true,
				ConflictsWith:    []string{schemaNodeNetworkCIDR},
				RequiredWith:     []string{schemaNodeNetworkAddress},
				DiffSuppressFunc: nodeNetworkNetmaskDiffSuppress,
				ValidateDiagFunc: validateNodeNetworkNetmask,
				Description:      "IPv4 netmask in dotted-quad format, e.g. 255.255.255.0.",
			},
			schemaNodeNetworkNetmask6: {
				Type:             schema.TypeInt,
				Optional:         true,
				Computed:         true,
				ConflictsWith:    []string{schemaNodeNetworkCIDR6},
				RequiredWith:     []string{schemaNodeNetworkAddress6},
				Description:      "IPv6 netmask prefix length, between 0 and 128.",
				ValidateDiagFunc: validation.ToDiagFunc(validation.IntBetween(0, 128)),
			},
			schemaNodeNetworkOVSBonds: {
				Type:        schema.TypeString,
				Optional:    true,
				Description: "Space separated list of interfaces for an OVS bond. Only used when type is OVSBond.",
			},
			schemaNodeNetworkOVSBridge: {
				Type:        schema.TypeString,
				Optional:    true,
				Description: "The OVS bridge this port/bond belongs to. Only used when type is OVSPort, OVSIntPort or OVSBond.",
			},
			schemaNodeNetworkOVSOptions: {
				Type:        schema.TypeString,
				Optional:    true,
				Description: "Raw ovs-vsctl options for the interface, e.g. \"bond_mode=active-backup\" for an OVSBond.",
			},
			schemaNodeNetworkOVSPorts: {
				Type:        schema.TypeString,
				Optional:    true,
				Description: "Space separated list of interfaces attached to an OVS bridge. Only used when type is OVSBridge.",
			},
			schemaNodeNetworkOVSTag: {
				Type:             schema.TypeInt,
				Optional:         true,
				Description:      "VLAN tag for the OVS interface, between 1 and 4094.",
				ValidateDiagFunc: validation.ToDiagFunc(validation.IntBetween(1, 4094)),
			},
			schemaNodeNetworkSlaves: {
				Type:        schema.TypeString,
				Optional:    true,
				Description: "Space separated list of interfaces enslaved to a Linux bond. Only used when type is bond.",
			},
			schemaNodeNetworkVlanID: {
				Type:             schema.TypeInt,
				Optional:         true,
				Description:      "VLAN tag, between 1 and 4094. Only used when type is vlan.",
				ValidateDiagFunc: validation.ToDiagFunc(validation.IntBetween(1, 4094)),
			},
			schemaNodeNetworkVlanRawDevice: {
				Type:        schema.TypeString,
				Optional:    true,
				Description: "The underlying device for a VLAN interface, e.g. vmbr0. Only used when type is vlan.",
			},
			schemaNodeNetworkApply: {
				Type:     schema.TypeBool,
				Optional: true,
				Default:  true,
				Description: "Whether to activate the pending network configuration on the node " +
					"(equivalent to `ifreload -a`) after create/update. Deleting the resource always " +
					"applies, regardless of this setting, so the interface does not linger in a " +
					"pending-delete state.",
			},
		},
	}
}

func nodeNetworkId(node pveSDK.NodeName, iface pveSDK.NetworkInterfaceID) string {
	return clusterResourceId(node.String(), iface.String())
}

func nodeNetworkParseId(id string) (pveSDK.NodeName, pveSDK.NetworkInterfaceID, error) {
	nodeRaw, ifaceRaw, ok := strings.Cut(id, "/")
	if !ok || nodeRaw == "" || ifaceRaw == "" || strings.Contains(ifaceRaw, "/") {
		return "", "", fmt.Errorf("invalid resource format: %s. Must be <node>/<iface>", id)
	}
	node := pveSDK.NodeName(nodeRaw)
	if err := node.Validate(); err != nil {
		return "", "", err
	}
	iface := pveSDK.NetworkInterfaceID(ifaceRaw)
	if err := iface.Validate(); err != nil {
		return "", "", err
	}
	return node, iface, nil
}

func nodeNetworkBuildConfig(d *schema.ResourceData, isUpdate bool) pveSDK.ConfigNetwork {
	config := pveSDK.ConfigNetwork{
		Node:      pveSDK.NodeName(d.Get(schemaNodeNetworkNode).(string)),
		Iface:     pveSDK.NetworkInterfaceID(d.Get(schemaNodeNetworkIface).(string)),
		Type:      pveSDK.NetworkInterfaceType(d.Get(schemaNodeNetworkType).(string)),
		Autostart: util.Pointer(d.Get(schemaNodeNetworkAutostart).(bool)),
	}

	if nodeNetworkConfigIsSet(d, schemaNodeNetworkBridgeVlanAware) {
		config.BridgeVlanAware = util.Pointer(d.Get(schemaNodeNetworkBridgeVlanAware).(bool))
	}

	// IPv4: send only the representation configured by the user (CIDR or address+netmask)
	// so PVE never receives a stale computed value or a prefix-length netmask ("24").
	if nodeNetworkConfigIsSet(d, schemaNodeNetworkCIDR) {
		if v := d.Get(schemaNodeNetworkCIDR).(string); v != "" {
			config.CIDR = util.Pointer(pveSDK.IPv4CIDR(v))
		}
	} else if nodeNetworkConfigIsSet(d, schemaNodeNetworkAddress) || nodeNetworkConfigIsSet(d, schemaNodeNetworkNetmask) {
		if v := d.Get(schemaNodeNetworkAddress).(string); v != "" {
			config.Address = util.Pointer(pveSDK.IPv4Address(v))
		}
		if v := d.Get(schemaNodeNetworkNetmask).(string); v != "" {
			config.Netmask = util.Pointer(normalizeIPv4NetmaskForAPI(v))
		}
	} else if isUpdate && (d.HasChange(schemaNodeNetworkCIDR) || d.HasChange(schemaNodeNetworkAddress) || d.HasChange(schemaNodeNetworkNetmask) || d.Get(schemaNodeNetworkCIDR).(string) != "" || d.Get(schemaNodeNetworkAddress).(string) != "") {
		config.CIDR = util.Pointer(pveSDK.IPv4CIDR(""))
	}

	// IPv6: same mutual exclusion and deletion semantics as IPv4.
	if nodeNetworkConfigIsSet(d, schemaNodeNetworkCIDR6) {
		if v := d.Get(schemaNodeNetworkCIDR6).(string); v != "" {
			config.CIDR6 = util.Pointer(pveSDK.IPv6CIDR(v))
		}
	} else if nodeNetworkConfigIsSet(d, schemaNodeNetworkAddress6) || nodeNetworkConfigIsSet(d, schemaNodeNetworkNetmask6) {
		if v := d.Get(schemaNodeNetworkAddress6).(string); v != "" {
			config.Address6 = util.Pointer(pveSDK.IPv6Address(v))
		}
		if nodeNetworkConfigIsSet(d, schemaNodeNetworkNetmask6) {
			v := d.Get(schemaNodeNetworkNetmask6).(int)
			if v != 0 {
				config.Netmask6 = util.Pointer(v)
			} else if isUpdate && d.HasChange(schemaNodeNetworkNetmask6) {
				config.Netmask6 = util.Pointer(0)
			}
		}
	} else if isUpdate && (d.HasChange(schemaNodeNetworkCIDR6) || d.HasChange(schemaNodeNetworkAddress6) || d.HasChange(schemaNodeNetworkNetmask6) || d.Get(schemaNodeNetworkCIDR6).(string) != "" || d.Get(schemaNodeNetworkAddress6).(string) != "") {
		config.CIDR6 = util.Pointer(pveSDK.IPv6CIDR(""))
	}

	optionalString := func(key string) *string {
		if v, ok := d.GetOk(key); ok {
			s := v.(string)
			return &s
		}
		if isUpdate && d.HasChange(key) {
			empty := ""
			return &empty
		}
		return nil
	}
	optionalInt := func(key string) *int {
		if v, ok := d.GetOk(key); ok {
			n := v.(int)
			return &n
		}
		if isUpdate && d.HasChange(key) {
			zero := 0
			return &zero
		}
		return nil
	}

	config.BondMode = optionalString(schemaNodeNetworkBondMode)
	config.BondPrimary = optionalString(schemaNodeNetworkBondPrimary)
	config.BondXmitHashPolicy = optionalString(schemaNodeNetworkBondXmitHashPolicy)
	config.BridgePorts = optionalString(schemaNodeNetworkBridgePorts)
	config.Comments = optionalString(schemaNodeNetworkComments)
	config.Comments6 = optionalString(schemaNodeNetworkComments6)
	if v := optionalString(schemaNodeNetworkGateway); v != nil {
		config.Gateway = util.Pointer(pveSDK.IPv4Address(*v))
	}
	if v := optionalString(schemaNodeNetworkGateway6); v != nil {
		config.Gateway6 = util.Pointer(pveSDK.IPv6Address(*v))
	}
	if v := optionalInt(schemaNodeNetworkMTU); v != nil {
		config.MTU = util.Pointer(pveSDK.MTU(*v))
	}
	config.OVSBonds = optionalString(schemaNodeNetworkOVSBonds)
	config.OVSBridge = optionalString(schemaNodeNetworkOVSBridge)
	config.OVSOptions = optionalString(schemaNodeNetworkOVSOptions)
	config.OVSPorts = optionalString(schemaNodeNetworkOVSPorts)
	config.OVSTag = optionalInt(schemaNodeNetworkOVSTag)
	config.Slaves = optionalString(schemaNodeNetworkSlaves)
	config.VlanID = optionalInt(schemaNodeNetworkVlanID)
	config.VlanRawDevice = optionalString(schemaNodeNetworkVlanRawDevice)

	return config
}

func stringOrEmpty(v *string) string {
	if v == nil {
		return ""
	}
	return *v
}

func stringerOrEmpty[T interface{ String() string }](v *T) string {
	if v == nil {
		return ""
	}
	return (*v).String()
}

func intOrZero(v *int) int {
	if v == nil {
		return 0
	}
	return *v
}

func boolOrFalse(v *bool) bool {
	if v == nil {
		return false
	}
	return *v
}

func nodeNetworkSetResourceData(d *schema.ResourceData, config pveSDK.ConfigNetwork) error {
	var mtu int
	if config.MTU != nil {
		mtu = int(*config.MTU)
	}

	data := map[string]any{
		schemaNodeNetworkNode:               config.Node.String(),
		schemaNodeNetworkIface:              config.Iface.String(),
		schemaNodeNetworkType:               config.Type.String(),
		schemaNodeNetworkAddress:            stringerOrEmpty(config.Address),
		schemaNodeNetworkAddress6:           stringerOrEmpty(config.Address6),
		schemaNodeNetworkAutostart:          boolOrFalse(config.Autostart),
		schemaNodeNetworkBondMode:           stringOrEmpty(config.BondMode),
		schemaNodeNetworkBondPrimary:        stringOrEmpty(config.BondPrimary),
		schemaNodeNetworkBondXmitHashPolicy: stringOrEmpty(config.BondXmitHashPolicy),
		schemaNodeNetworkBridgePorts:        stringOrEmpty(config.BridgePorts),
		schemaNodeNetworkBridgeVlanAware:    boolOrFalse(config.BridgeVlanAware),
		schemaNodeNetworkCIDR:               stringerOrEmpty(config.CIDR),
		schemaNodeNetworkCIDR6:              stringerOrEmpty(config.CIDR6),
		schemaNodeNetworkComments:           stringOrEmpty(config.Comments),
		schemaNodeNetworkComments6:          stringOrEmpty(config.Comments6),
		schemaNodeNetworkGateway:            stringerOrEmpty(config.Gateway),
		schemaNodeNetworkGateway6:           stringerOrEmpty(config.Gateway6),
		schemaNodeNetworkMTU:                mtu,
		schemaNodeNetworkNetmask:            stringOrEmpty(config.Netmask),
		schemaNodeNetworkNetmask6:           intOrZero(config.Netmask6),
		schemaNodeNetworkOVSBonds:           stringOrEmpty(config.OVSBonds),
		schemaNodeNetworkOVSBridge:          stringOrEmpty(config.OVSBridge),
		schemaNodeNetworkOVSOptions:         stringOrEmpty(config.OVSOptions),
		schemaNodeNetworkOVSPorts:           stringOrEmpty(config.OVSPorts),
		schemaNodeNetworkOVSTag:             intOrZero(config.OVSTag),
		schemaNodeNetworkSlaves:             stringOrEmpty(config.Slaves),
		schemaNodeNetworkVlanID:             intOrZero(config.VlanID),
		schemaNodeNetworkVlanRawDevice:      stringOrEmpty(config.VlanRawDevice),
	}

	for key, value := range data {
		if err := d.Set(key, value); err != nil {
			return fmt.Errorf("error setting %s: %w", key, err)
		}
	}
	return nil
}

func resourceNodeNetworkCreate(ctx context.Context, d *schema.ResourceData, meta any) diag.Diagnostics {
	pconf := meta.(*providerConfiguration)
	client := pconf.NewClient
	lock := pmParallelBegin(pconf)
	defer lock.unlock()

	config := nodeNetworkBuildConfig(d, false)

	if err := client.Network.Create(ctx, config); err != nil {
		return diag.FromErr(err)
	}

	d.SetId(nodeNetworkId(config.Node, config.Iface))

	if d.Get(schemaNodeNetworkApply).(bool) {
		if err := client.Network.Apply(ctx, config.Node); err != nil {
			return diag.FromErr(err)
		}
	}

	return diag.FromErr(_resourceNodeNetworkRead(ctx, d, meta))
}

func resourceNodeNetworkRead(ctx context.Context, d *schema.ResourceData, meta any) diag.Diagnostics {
	pconf := meta.(*providerConfiguration)
	lock := pmParallelBegin(pconf)
	defer lock.unlock()
	return diag.FromErr(_resourceNodeNetworkRead(ctx, d, meta))
}

func _resourceNodeNetworkRead(ctx context.Context, d *schema.ResourceData, meta any) error {
	pconf := meta.(*providerConfiguration)
	client := pconf.NewClient

	node, iface, err := nodeNetworkParseId(d.Id())
	if err != nil {
		d.SetId("")
		return fmt.Errorf("unexpected error when trying to read and parse resource id: %w", err)
	}

	raw, err := client.Network.Read(ctx, node, iface)
	if err != nil {
		if errors.Is(err, pveSDK.Error.ResourceDoesNotExist()) {
			d.SetId("")
			return nil
		}
		return err
	}

	d.SetId(nodeNetworkId(node, iface))
	return nodeNetworkSetResourceData(d, raw.Get())
}

func resourceNodeNetworkUpdate(ctx context.Context, d *schema.ResourceData, meta any) diag.Diagnostics {
	pconf := meta.(*providerConfiguration)
	client := pconf.NewClient
	lock := pmParallelBegin(pconf)
	defer lock.unlock()

	config := nodeNetworkBuildConfig(d, true)

	if err := client.Network.Update(ctx, config); err != nil {
		return diag.FromErr(err)
	}

	if d.Get(schemaNodeNetworkApply).(bool) {
		if err := client.Network.Apply(ctx, config.Node); err != nil {
			return diag.FromErr(err)
		}
	}

	return diag.FromErr(_resourceNodeNetworkRead(ctx, d, meta))
}

func resourceNodeNetworkDelete(ctx context.Context, d *schema.ResourceData, meta any) diag.Diagnostics {
	pconf := meta.(*providerConfiguration)
	client := pconf.NewClient
	lock := pmParallelBegin(pconf)
	defer lock.unlock()

	node, iface, err := nodeNetworkParseId(d.Id())
	if err != nil {
		return diag.FromErr(err)
	}

	if _, err := client.Network.Delete(ctx, node, iface); err != nil {
		return diag.FromErr(err)
	}

	// Unlike Create/Update, Delete always applies: leaving the removal pending would keep the
	// (already deleted from state) interface active on the node until someone applies out of
	// band, silently drifting from what Terraform believes the node looks like.
	if err := client.Network.Apply(ctx, node); err != nil {
		return diag.FromErr(err)
	}

	return nil
}
