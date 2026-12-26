package proxmox

import (
	"context"
	"errors"
	"fmt"
	"os"
	"regexp"
	"testing"

	pveSDK "github.com/Telmate/proxmox-api-go/proxmox"
	"github.com/hashicorp/go-cty/cty"
	"github.com/hashicorp/terraform-plugin-sdk/v2/diag"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/acctest"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/resource"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/schema"
	"github.com/hashicorp/terraform-plugin-sdk/v2/terraform"
	"github.com/stretchr/testify/require"
)

func ptr[T any](v T) *T { return &v }

func Test_nodeNetworkId(t *testing.T) {
	tests := []struct {
		name   string
		node   pveSDK.NodeName
		iface  pveSDK.NetworkInterfaceID
		output string
	}{
		{name: "basic", node: "pve1", iface: "vmbr0", output: "pve1/vmbr0"},
		{name: "bond", node: "pve-node-2", iface: "bond0", output: "pve-node-2/bond0"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			require.Equal(t, test.output, nodeNetworkId(test.node, test.iface))
		})
	}
}

func Test_nodeNetworkParseId(t *testing.T) {
	tests := []struct {
		name      string
		input     string
		node      pveSDK.NodeName
		iface     pveSDK.NetworkInterfaceID
		errString string
	}{
		{name: "basic", input: "pve1/vmbr0", node: "pve1", iface: "vmbr0"},
		{name: "bond", input: "pve-node-2/bond0", node: "pve-node-2", iface: "bond0"},
		{name: "invalid, no separator", input: "pve1", errString: "invalid resource format: pve1. Must be <node>/<iface>"},
		{name: "invalid, trailing segment", input: "pve1/vmbr99/extra", errString: "invalid resource format: pve1/vmbr99/extra. Must be <node>/<iface>"},
		{name: "invalid, empty node", input: "/vmbr0", errString: "invalid resource format: /vmbr0. Must be <node>/<iface>"},
		{name: "invalid, empty iface", input: "pve1/", errString: "invalid resource format: pve1/. Must be <node>/<iface>"},
		{name: "invalid, dot iface", input: "pve1/.", errString: pveSDK.NetworkInterfaceID_Error_Illegal},
		{name: "invalid, dotdot iface", input: "pve1/..", errString: pveSDK.NetworkInterfaceID_Error_Illegal},
		{name: "invalid, iface too long", input: "pve1/vmbr123456789012", errString: pveSDK.NetworkInterfaceID_Error_Length},
		{name: "invalid, iface whitespace", input: "pve1/vmbr 0", errString: pveSDK.NetworkInterfaceID_Error_Illegal},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			node, iface, err := nodeNetworkParseId(test.input)
			if test.errString != "" {
				require.EqualError(t, err, test.errString)
				return
			}
			require.NoError(t, err)
			require.Equal(t, test.node, node)
			require.Equal(t, test.iface, iface)
		})
	}
}

func Test_nodeNetworkId_roundTrip(t *testing.T) {
	node, iface, err := nodeNetworkParseId(nodeNetworkId("pve1", "vmbr100"))
	require.NoError(t, err)
	require.Equal(t, pveSDK.NodeName("pve1"), node)
	require.Equal(t, pveSDK.NetworkInterfaceID("vmbr100"), iface)
}

func testNodeNetworkResourceData(t *testing.T, raw map[string]any) *schema.ResourceData {
	t.Helper()
	return schema.TestResourceDataRaw(t, resourceNodeNetwork().Schema, raw)
}

func Test_nodeNetworkBuildConfig(t *testing.T) {
	tests := []struct {
		name   string
		input  map[string]any
		output pveSDK.ConfigNetwork
	}{
		{
			name: "minimal bridge",
			input: map[string]any{
				schemaNodeNetworkNode:  "pve1",
				schemaNodeNetworkIface: "vmbr99",
				schemaNodeNetworkType:  "bridge",
			},
			output: pveSDK.ConfigNetwork{
				Node:      "pve1",
				Iface:     "vmbr99",
				Type:      pveSDK.NetworkInterfaceTypeBridge,
				Autostart: ptr(true),
			},
		},
		{
			name: "full bridge with CIDR",
			input: map[string]any{
				schemaNodeNetworkNode:            "pve1",
				schemaNodeNetworkIface:           "vmbr99",
				schemaNodeNetworkType:            "bridge",
				schemaNodeNetworkAutostart:       true,
				schemaNodeNetworkBridgePorts:     "eth0",
				schemaNodeNetworkBridgeVlanAware: true,
				schemaNodeNetworkCIDR:            "192.168.1.10/24",
				schemaNodeNetworkCIDR6:           "fd00:1::10/64",
				schemaNodeNetworkComments:        "managed by terraform",
				schemaNodeNetworkComments6:       "managed by terraform (v6)",
				schemaNodeNetworkGateway:         "192.168.1.1",
				schemaNodeNetworkGateway6:        "fd00:1::1",
				schemaNodeNetworkMTU:             9000,
			},
			output: pveSDK.ConfigNetwork{
				Node:            "pve1",
				Iface:           "vmbr99",
				Type:            pveSDK.NetworkInterfaceTypeBridge,
				Autostart:       ptr(true),
				BridgePorts:     ptr("eth0"),
				BridgeVlanAware: ptr(true),
				CIDR:            ptr(pveSDK.IPv4CIDR("192.168.1.10/24")),
				CIDR6:           ptr(pveSDK.IPv6CIDR("fd00:1::10/64")),
				Comments:        ptr("managed by terraform"),
				Comments6:       ptr("managed by terraform (v6)"),
				Gateway:         ptr(pveSDK.IPv4Address("192.168.1.1")),
				Gateway6:        ptr(pveSDK.IPv6Address("fd00:1::1")),
				MTU:             ptr(pveSDK.MTU(9000)),
			},
		},
		{
			name: "bridge with address and netmask (normalizes prefix netmask)",
			input: map[string]any{
				schemaNodeNetworkNode:     "pve1",
				schemaNodeNetworkIface:    "vmbr98",
				schemaNodeNetworkType:     "bridge",
				schemaNodeNetworkAddress:  "192.168.1.10",
				schemaNodeNetworkNetmask:  "24",
				schemaNodeNetworkAddress6: "fd00:1::10",
				schemaNodeNetworkNetmask6: 64,
			},
			output: pveSDK.ConfigNetwork{
				Node:      "pve1",
				Iface:     "vmbr98",
				Type:      pveSDK.NetworkInterfaceTypeBridge,
				Autostart: ptr(true),
				Address:   ptr(pveSDK.IPv4Address("192.168.1.10")),
				Netmask:   ptr("255.255.255.0"),
				Address6:  ptr(pveSDK.IPv6Address("fd00:1::10")),
				Netmask6:  ptr(64),
			},
		},
		{
			name: "bond",
			input: map[string]any{
				schemaNodeNetworkNode:               "pve1",
				schemaNodeNetworkIface:              "bond0",
				schemaNodeNetworkType:               "bond",
				schemaNodeNetworkBondMode:           "active-backup",
				schemaNodeNetworkBondPrimary:        "eth0",
				schemaNodeNetworkBondXmitHashPolicy: "layer2",
				schemaNodeNetworkSlaves:             "eth0 eth1",
			},
			output: pveSDK.ConfigNetwork{
				Node:               "pve1",
				Iface:              "bond0",
				Type:               pveSDK.NetworkInterfaceTypeBond,
				Autostart:          ptr(true),
				BondMode:           ptr("active-backup"),
				BondPrimary:        ptr("eth0"),
				BondXmitHashPolicy: ptr("layer2"),
				Slaves:             ptr("eth0 eth1"),
			},
		},
		{
			name: "vlan",
			input: map[string]any{
				schemaNodeNetworkNode:          "pve1",
				schemaNodeNetworkIface:         "vmbr0.100",
				schemaNodeNetworkType:          "vlan",
				schemaNodeNetworkVlanID:        100,
				schemaNodeNetworkVlanRawDevice: "vmbr0",
			},
			output: pveSDK.ConfigNetwork{
				Node:          "pve1",
				Iface:         "vmbr0.100",
				Type:          pveSDK.NetworkInterfaceTypeVlan,
				Autostart:     ptr(true),
				VlanID:        ptr(100),
				VlanRawDevice: ptr("vmbr0"),
			},
		},
		{
			name: "ovs bond",
			input: map[string]any{
				schemaNodeNetworkNode:       "pve1",
				schemaNodeNetworkIface:      "bond1",
				schemaNodeNetworkType:       "OVSBond",
				schemaNodeNetworkOVSBonds:   "eth0 eth1",
				schemaNodeNetworkOVSBridge:  "vmbr0",
				schemaNodeNetworkOVSOptions: "bond_mode=active-backup",
				schemaNodeNetworkOVSPorts:   "eth0 eth1",
				schemaNodeNetworkOVSTag:     10,
			},
			output: pveSDK.ConfigNetwork{
				Node:       "pve1",
				Iface:      "bond1",
				Type:       pveSDK.NetworkInterfaceTypeOVSBond,
				Autostart:  ptr(true),
				OVSBonds:   ptr("eth0 eth1"),
				OVSBridge:  ptr("vmbr0"),
				OVSOptions: ptr("bond_mode=active-backup"),
				OVSPorts:   ptr("eth0 eth1"),
				OVSTag:     ptr(10),
			},
		},
		{
			name: "autostart explicitly false",
			input: map[string]any{
				schemaNodeNetworkNode:      "pve1",
				schemaNodeNetworkIface:     "vmbr1",
				schemaNodeNetworkType:      "bridge",
				schemaNodeNetworkAutostart: false,
			},
			output: pveSDK.ConfigNetwork{
				Node:      "pve1",
				Iface:     "vmbr1",
				Type:      pveSDK.NetworkInterfaceTypeBridge,
				Autostart: ptr(false),
			},
		},
		{
			name: "bridge_vlan_aware explicitly false",
			input: map[string]any{
				schemaNodeNetworkNode:            "pve1",
				schemaNodeNetworkIface:           "vmbr2",
				schemaNodeNetworkType:            "bridge",
				schemaNodeNetworkBridgeVlanAware: false,
			},
			output: pveSDK.ConfigNetwork{
				Node:            "pve1",
				Iface:           "vmbr2",
				Type:            pveSDK.NetworkInterfaceTypeBridge,
				Autostart:       ptr(true),
				BridgeVlanAware: ptr(false),
			},
		},
		{
			name: "netmask6 zero is treated as unset",
			input: map[string]any{
				schemaNodeNetworkNode:     "pve1",
				schemaNodeNetworkIface:    "vmbr3",
				schemaNodeNetworkType:     "bridge",
				schemaNodeNetworkNetmask6: 0,
			},
			output: pveSDK.ConfigNetwork{
				Node:      "pve1",
				Iface:     "vmbr3",
				Type:      pveSDK.NetworkInterfaceTypeBridge,
				Autostart: ptr(true),
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			d := testNodeNetworkResourceData(t, test.input)
			require.Equal(t, test.output, nodeNetworkBuildConfig(d, false))
		})
	}
}

func Test_nodeNetworkSetResourceData(t *testing.T) {
	tests := []struct {
		name   string
		input  pveSDK.ConfigNetwork
		output map[string]any
	}{
		{
			name: "minimal bridge",
			input: pveSDK.ConfigNetwork{
				Node:  "pve1",
				Iface: "vmbr99",
				Type:  pveSDK.NetworkInterfaceTypeBridge,
			},
			output: map[string]any{
				schemaNodeNetworkNode:               "pve1",
				schemaNodeNetworkIface:              "vmbr99",
				schemaNodeNetworkType:               "bridge",
				schemaNodeNetworkAddress:            "",
				schemaNodeNetworkAddress6:           "",
				schemaNodeNetworkAutostart:          false,
				schemaNodeNetworkBondMode:           "",
				schemaNodeNetworkBondPrimary:        "",
				schemaNodeNetworkBondXmitHashPolicy: "",
				schemaNodeNetworkBridgePorts:        "",
				schemaNodeNetworkBridgeVlanAware:    false,
				schemaNodeNetworkCIDR:               "",
				schemaNodeNetworkCIDR6:              "",
				schemaNodeNetworkComments:           "",
				schemaNodeNetworkComments6:          "",
				schemaNodeNetworkGateway:            "",
				schemaNodeNetworkGateway6:           "",
				schemaNodeNetworkMTU:                0,
				schemaNodeNetworkNetmask:            "",
				schemaNodeNetworkNetmask6:           0,
				schemaNodeNetworkOVSBonds:           "",
				schemaNodeNetworkOVSBridge:          "",
				schemaNodeNetworkOVSOptions:         "",
				schemaNodeNetworkOVSPorts:           "",
				schemaNodeNetworkOVSTag:             0,
				schemaNodeNetworkSlaves:             "",
				schemaNodeNetworkVlanID:             0,
				schemaNodeNetworkVlanRawDevice:      "",
			},
		},
		{
			name: "full bridge",
			input: pveSDK.ConfigNetwork{
				Node:            "pve1",
				Iface:           "vmbr99",
				Type:            pveSDK.NetworkInterfaceTypeBridge,
				Address:         ptr(pveSDK.IPv4Address("192.168.1.10")),
				Address6:        ptr(pveSDK.IPv6Address("2001:db8::10")),
				Autostart:       ptr(true),
				BridgePorts:     ptr("eth0"),
				BridgeVlanAware: ptr(true),
				CIDR:            ptr(pveSDK.IPv4CIDR("192.168.1.0/24")),
				CIDR6:           ptr(pveSDK.IPv6CIDR("2001:db8::/64")),
				Comments:        ptr("managed by terraform"),
				Gateway:         ptr(pveSDK.IPv4Address("192.168.1.1")),
				MTU:             ptr(pveSDK.MTU(9000)),
				Netmask:         ptr("255.255.255.0"),
				Netmask6:        ptr(64),
			},
			output: map[string]any{
				schemaNodeNetworkNode:               "pve1",
				schemaNodeNetworkIface:              "vmbr99",
				schemaNodeNetworkType:               "bridge",
				schemaNodeNetworkAddress:            "192.168.1.10",
				schemaNodeNetworkAddress6:           "2001:db8::10",
				schemaNodeNetworkAutostart:          true,
				schemaNodeNetworkBondMode:           "",
				schemaNodeNetworkBondPrimary:        "",
				schemaNodeNetworkBondXmitHashPolicy: "",
				schemaNodeNetworkBridgePorts:        "eth0",
				schemaNodeNetworkBridgeVlanAware:    true,
				schemaNodeNetworkCIDR:               "192.168.1.0/24",
				schemaNodeNetworkCIDR6:              "2001:db8::/64",
				schemaNodeNetworkComments:           "managed by terraform",
				schemaNodeNetworkComments6:          "",
				schemaNodeNetworkGateway:            "192.168.1.1",
				schemaNodeNetworkGateway6:           "",
				schemaNodeNetworkMTU:                9000,
				schemaNodeNetworkNetmask:            "255.255.255.0",
				schemaNodeNetworkNetmask6:           64,
				schemaNodeNetworkOVSBonds:           "",
				schemaNodeNetworkOVSBridge:          "",
				schemaNodeNetworkOVSOptions:         "",
				schemaNodeNetworkOVSPorts:           "",
				schemaNodeNetworkOVSTag:             0,
				schemaNodeNetworkSlaves:             "",
				schemaNodeNetworkVlanID:             0,
				schemaNodeNetworkVlanRawDevice:      "",
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			d := testNodeNetworkResourceData(t, map[string]any{
				schemaNodeNetworkNode:  string(test.input.Node),
				schemaNodeNetworkIface: string(test.input.Iface),
				schemaNodeNetworkType:  string(test.input.Type),
			})
			require.NoError(t, nodeNetworkSetResourceData(d, test.input))
			for key, want := range test.output {
				require.Equal(t, want, d.Get(key), "key %s", key)
			}
		})
	}
}

func Test_resourceNodeNetwork_schema(t *testing.T) {
	s := resourceNodeNetwork()
	require.NoError(t, s.InternalValidate(nil, true))

	forceNew := []string{schemaNodeNetworkNode, schemaNodeNetworkIface, schemaNodeNetworkType}
	for _, key := range forceNew {
		require.True(t, s.Schema[key].ForceNew, "%s should be ForceNew", key)
		require.True(t, s.Schema[key].Required, "%s should be Required", key)
	}

	require.True(t, s.Schema[schemaNodeNetworkApply].Optional)
	require.Equal(t, true, s.Schema[schemaNodeNetworkApply].Default)

	netmask6Diag := s.Schema[schemaNodeNetworkNetmask6].ValidateDiagFunc
	require.NotNil(t, netmask6Diag)
	require.False(t, netmask6Diag(0, cty.Path{}).HasError())
	require.False(t, netmask6Diag(128, cty.Path{}).HasError())
	require.True(t, netmask6Diag(-1, cty.Path{}).HasError())
	require.True(t, netmask6Diag(129, cty.Path{}).HasError())

	mtuDiag := s.Schema[schemaNodeNetworkMTU].ValidateDiagFunc
	require.NotNil(t, mtuDiag)
	for _, validMTU := range []int{576, 1500, 65520} {
		require.False(t, mtuDiag(validMTU, cty.Path{}).HasError(), "mtu %d should be valid", validMTU)
	}
	for _, invalidMTU := range []int{-1, 100, 65536, 67036} {
		require.True(t, mtuDiag(invalidMTU, cty.Path{}).HasError(), "mtu %d should be rejected", invalidMTU)
	}

	for _, key := range []string{schemaNodeNetworkVlanID, schemaNodeNetworkOVSTag} {
		diagFn := s.Schema[key].ValidateDiagFunc
		require.NotNil(t, diagFn, "%s should have ValidateDiagFunc", key)
		require.False(t, diagFn(1, cty.Path{}).HasError(), "%s=1 should be valid", key)
		require.False(t, diagFn(4094, cty.Path{}).HasError(), "%s=4094 should be valid", key)
		require.True(t, diagFn(0, cty.Path{}).HasError(), "%s=0 should be rejected", key)
		require.True(t, diagFn(4095, cty.Path{}).HasError(), "%s=4095 should be rejected", key)
	}
}

type stubNetworkClient struct {
	pveSDK.NetworkInterface
	readFunc func(ctx context.Context, node pveSDK.NodeName, iface pveSDK.NetworkInterfaceID) (pveSDK.RawConfigNetwork, error)
}

func (s *stubNetworkClient) Read(ctx context.Context, node pveSDK.NodeName, iface pveSDK.NetworkInterfaceID) (pveSDK.RawConfigNetwork, error) {
	return s.readFunc(ctx, node, iface)
}

type stubRawConfigNetwork struct {
	pveSDK.RawConfigNetwork
	cfg pveSDK.ConfigNetwork
}

func (s *stubRawConfigNetwork) Get() pveSDK.ConfigNetwork {
	return s.cfg
}

func TestResourceNodeNetworkRead(t *testing.T) {
	ctx := context.Background()

	t.Run("Case A: transient API error preserves ID and returns error", func(t *testing.T) {
		apiErr := &pveSDK.ApiError{Code: "500", Message: "internal server error"}
		stub := &stubNetworkClient{
			readFunc: func(context.Context, pveSDK.NodeName, pveSDK.NetworkInterfaceID) (pveSDK.RawConfigNetwork, error) {
				return nil, apiErr
			},
		}
		d := testNodeNetworkResourceData(t, map[string]any{
			schemaNodeNetworkNode:  "pve1",
			schemaNodeNetworkIface: "vmbr99",
			schemaNodeNetworkType:  "bridge",
		})
		d.SetId("pve1/vmbr99")

		err := _resourceNodeNetworkRead(ctx, d, &providerConfiguration{
			NewClient: &pveSDK.ClientNew{Network: stub},
		})
		require.Error(t, err)
		require.ErrorIs(t, err, apiErr)
		require.Equal(t, "pve1/vmbr99", d.Id())
	})

	t.Run("Case A2: permission or network error preserves ID and returns error", func(t *testing.T) {
		netErr := errors.New("connection reset by peer")
		stub := &stubNetworkClient{
			readFunc: func(context.Context, pveSDK.NodeName, pveSDK.NetworkInterfaceID) (pveSDK.RawConfigNetwork, error) {
				return nil, netErr
			},
		}
		d := testNodeNetworkResourceData(t, map[string]any{
			schemaNodeNetworkNode:  "pve1",
			schemaNodeNetworkIface: "vmbr99",
			schemaNodeNetworkType:  "bridge",
		})
		d.SetId("pve1/vmbr99")

		err := _resourceNodeNetworkRead(ctx, d, &providerConfiguration{
			NewClient: &pveSDK.ClientNew{Network: stub},
		})
		require.ErrorIs(t, err, netErr)
		require.Equal(t, "pve1/vmbr99", d.Id())
	})

	t.Run("Case B: ResourceDoesNotExist clears ID and returns nil", func(t *testing.T) {
		notFoundErr := pveSDK.Error.ResourceDoesNotExist()
		stub := &stubNetworkClient{
			readFunc: func(context.Context, pveSDK.NodeName, pveSDK.NetworkInterfaceID) (pveSDK.RawConfigNetwork, error) {
				return nil, notFoundErr
			},
		}
		d := testNodeNetworkResourceData(t, map[string]any{
			schemaNodeNetworkNode:  "pve1",
			schemaNodeNetworkIface: "vmbr99",
			schemaNodeNetworkType:  "bridge",
		})
		d.SetId("pve1/vmbr99")

		err := _resourceNodeNetworkRead(ctx, d, &providerConfiguration{
			NewClient: &pveSDK.ClientNew{Network: stub},
		})
		require.NoError(t, err)
		require.Equal(t, "", d.Id())
	})

	t.Run("Case C: invalid ID format clears ID and returns error", func(t *testing.T) {
		stub := &stubNetworkClient{
			readFunc: func(context.Context, pveSDK.NodeName, pveSDK.NetworkInterfaceID) (pveSDK.RawConfigNetwork, error) {
				t.Fatal("Read should not be called for invalid ID")
				return nil, nil
			},
		}
		for _, badID := range []string{"invalid-id-without-slash", "pve1/vmbr99/extra"} {
			d := testNodeNetworkResourceData(t, map[string]any{})
			d.SetId(badID)

			err := _resourceNodeNetworkRead(ctx, d, &providerConfiguration{
				NewClient: &pveSDK.ClientNew{Network: stub},
			})
			require.Error(t, err, "ID %q should fail", badID)
			require.Equal(t, "", d.Id())
		}
	})

	t.Run("Case D: valid read populates schema attributes and preserves ID", func(t *testing.T) {
		stub := &stubNetworkClient{
			readFunc: func(context.Context, pveSDK.NodeName, pveSDK.NetworkInterfaceID) (pveSDK.RawConfigNetwork, error) {
				return &stubRawConfigNetwork{
					cfg: pveSDK.ConfigNetwork{
						Node:            "pve1",
						Iface:           "vmbr99",
						Type:            pveSDK.NetworkInterfaceTypeBridge,
						Autostart:       ptr(true),
						BridgeVlanAware: ptr(false),
						Comments:        ptr("lab bridge"),
						MTU:             ptr(pveSDK.MTU(9000)),
					},
				}, nil
			},
		}
		d := testNodeNetworkResourceData(t, map[string]any{})
		d.SetId("pve1/vmbr99")

		err := _resourceNodeNetworkRead(ctx, d, &providerConfiguration{
			NewClient: &pveSDK.ClientNew{Network: stub},
		})
		require.NoError(t, err)
		require.Equal(t, "pve1/vmbr99", d.Id())
		require.Equal(t, "pve1", d.Get(schemaNodeNetworkNode))
		require.Equal(t, "vmbr99", d.Get(schemaNodeNetworkIface))
		require.Equal(t, "bridge", d.Get(schemaNodeNetworkType))
		require.Equal(t, true, d.Get(schemaNodeNetworkAutostart))
		require.Equal(t, false, d.Get(schemaNodeNetworkBridgeVlanAware))
		require.Equal(t, "lab bridge", d.Get(schemaNodeNetworkComments))
		require.Equal(t, 9000, d.Get(schemaNodeNetworkMTU))
	})
}

func testAccNodeNetworkTargetNode() string {
	if v := os.Getenv("PM_NODE"); v != "" {
		return v
	}
	return testAccProxmoxTargetNode
}

func testAccNodeNetworkIsolatedIface() string {
	return "vmbr9" + acctest.RandStringFromCharSet(2, "0123456789")
}

func testAccNodeNetworkProviderFactory(out **pveSDK.ClientNew) map[string]func() (*schema.Provider, error) {
	return map[string]func() (*schema.Provider, error){
		"proxmox": func() (*schema.Provider, error) {
			p := Provider()
			origConfigure := p.ConfigureContextFunc
			p.ConfigureContextFunc = func(ctx context.Context, d *schema.ResourceData) (any, diag.Diagnostics) {
				meta, diags := origConfigure(ctx, d)
				if !diags.HasError() {
					if pconf, ok := meta.(*providerConfiguration); ok && out != nil {
						*out = pconf.NewClient
					}
				}
				return meta, diags
			}
			ConfigureLogger(true, "../../acctest.log", map[string]string{"_default": "debug", "_capturelog": ""})
			return p, nil
		},
	}
}

func testAccCheckNodeNetworkDestroy(client **pveSDK.ClientNew) resource.TestCheckFunc {
	return func(s *terraform.State) error {
		if client == nil || *client == nil {
			return errors.New("proxmox client was not initialized during acceptance test")
		}
		ctx := context.Background()
		for _, rs := range s.RootModule().Resources {
			if rs.Type != "proxmox_node_network" {
				continue
			}
			node, iface, err := nodeNetworkParseId(rs.Primary.ID)
			if err != nil {
				return err
			}
			_, err = (*client).Network.Read(ctx, node, iface)
			if err == nil {
				return fmt.Errorf("network interface %s/%s still exists after destroy", node, iface)
			}
			if !errors.Is(err, pveSDK.Error.ResourceDoesNotExist()) {
				return fmt.Errorf("unexpected error checking destroy of %s/%s: %w", node, iface, err)
			}
		}
		return nil
	}
}

func testAccNodeNetworkIsolatedBridge(resourceName, node, iface string, apply *bool) string {
	applyLine := ""
	if apply != nil {
		applyLine = "  apply = " + map[bool]string{true: "true", false: "false"}[*apply] + "\n"
	}
	return `
resource "proxmox_node_network" "` + resourceName + `" {
  node    = "` + node + `"
  iface   = "` + iface + `"
  type    = "bridge"
  comments = "created by terraform acceptance test"
` + applyLine + `}
`
}

func TestAccProxmoxNodeNetwork_IsolatedBridgeCreate(t *testing.T) {
	resourceName := "acc_" + acctest.RandStringFromCharSet(6, acctest.CharSetAlpha)
	resourcePath := "proxmox_node_network." + resourceName
	node := testAccNodeNetworkTargetNode()
	iface := testAccNodeNetworkIsolatedIface()
	var client *pveSDK.ClientNew

	resource.Test(t, resource.TestCase{
		PreCheck:          func() { testAccPreCheck(t) },
		ProviderFactories: testAccNodeNetworkProviderFactory(&client),
		CheckDestroy:      testAccCheckNodeNetworkDestroy(&client),
		Steps: []resource.TestStep{
			{
				Config: testAccNodeNetworkIsolatedBridge(resourceName, node, iface, nil),
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckResourceAttr(resourcePath, "node", node),
					resource.TestCheckResourceAttr(resourcePath, "iface", iface),
					resource.TestCheckResourceAttr(resourcePath, "type", "bridge"),
					resource.TestCheckResourceAttr(resourcePath, "apply", "true"),
				),
			},
			{
				ResourceName:            resourcePath,
				ImportState:             true,
				ImportStateVerify:       true,
				ImportStateVerifyIgnore: []string{schemaNodeNetworkApply},
			},
		},
	})
}

func Test_nodeNetworkNetmaskHelpers(t *testing.T) {
	validMasks := map[string]int{
		"255.255.255.0":   24,
		"255.255.255.128": 25,
		"255.255.0.0":     16,
		"255.255.255.255": 32,
		"0.0.0.0":         0,
	}
	for mask, want := range validMasks {
		got, ok := ipv4NetmaskToPrefix(mask)
		require.True(t, ok, "expected valid mask %s", mask)
		require.Equal(t, want, got)
		require.Empty(t, validateNodeNetworkNetmask(mask, cty.Path{}))
	}

	invalidMasks := []string{"24", "255.0.255.0", "255.255.255.1", "not-an-ip", "fd00::1", "256.255.255.0"}
	for _, mask := range invalidMasks {
		_, ok := ipv4NetmaskToPrefix(mask)
		require.False(t, ok, "expected invalid mask %s", mask)
		require.NotEmpty(t, validateNodeNetworkNetmask(mask, cty.Path{}))
	}

	require.True(t, nodeNetworkNetmaskDiffSuppress("netmask", "24", "255.255.255.0", nil))
	require.True(t, nodeNetworkNetmaskDiffSuppress("netmask", "255.255.255.0", "24", nil))
	require.True(t, nodeNetworkNetmaskDiffSuppress("netmask", "25", "255.255.255.128", nil))
	require.False(t, nodeNetworkNetmaskDiffSuppress("netmask", "24", "255.255.0.0", nil))
	require.False(t, nodeNetworkNetmaskDiffSuppress("netmask", "24", "invalid", nil))

	require.Equal(t, "255.255.255.0", normalizeIPv4NetmaskForAPI("24"))
	require.Equal(t, "255.255.255.128", normalizeIPv4NetmaskForAPI("25"))
	require.Equal(t, "255.255.255.0", normalizeIPv4NetmaskForAPI("255.255.255.0"))
}

func TestAccProxmoxNodeNetwork_IsolatedBridgeUpdate(t *testing.T) {
	resourceName := "acc_" + acctest.RandStringFromCharSet(6, acctest.CharSetAlpha)
	resourcePath := "proxmox_node_network." + resourceName
	node := testAccNodeNetworkTargetNode()
	iface := testAccNodeNetworkIsolatedIface()
	var client *pveSDK.ClientNew

	resource.Test(t, resource.TestCase{
		PreCheck:          func() { testAccPreCheck(t) },
		ProviderFactories: testAccNodeNetworkProviderFactory(&client),
		CheckDestroy:      testAccCheckNodeNetworkDestroy(&client),
		Steps: []resource.TestStep{
			{
				Config: testAccNodeNetworkIsolatedBridge(resourceName, node, iface, nil),
				Check:  resource.TestCheckResourceAttr(resourcePath, "comments", "created by terraform acceptance test"),
			},
			{
				Config: fmt.Sprintf(`
resource "proxmox_node_network" "%s" {
  node     = "%s"
  iface    = "%s"
  type     = "bridge"
  comments = "updated by terraform acceptance test"
  mtu      = 9000
}
`, resourceName, node, iface),
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckResourceAttr(resourcePath, "comments", "updated by terraform acceptance test"),
					resource.TestCheckResourceAttr(resourcePath, "mtu", "9000"),
				),
			},
			{
				// Removing optional comments and mtu must clear them on PVE via delete= and leave zero drift.
				Config: fmt.Sprintf(`
resource "proxmox_node_network" "%s" {
  node  = "%s"
  iface = "%s"
  type  = "bridge"
}
`, resourceName, node, iface),
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckResourceAttr(resourcePath, "comments", ""),
					resource.TestCheckResourceAttr(resourcePath, "mtu", "0"),
				),
			},
		},
	})
}

func TestAccProxmoxNodeNetwork_NoApply(t *testing.T) {
	resourceName := "acc_" + acctest.RandStringFromCharSet(6, acctest.CharSetAlpha)
	resourcePath := "proxmox_node_network." + resourceName
	node := testAccNodeNetworkTargetNode()
	iface := testAccNodeNetworkIsolatedIface()
	noApply := false
	var client *pveSDK.ClientNew

	resource.Test(t, resource.TestCase{
		PreCheck:          func() { testAccPreCheck(t) },
		ProviderFactories: testAccNodeNetworkProviderFactory(&client),
		CheckDestroy:      testAccCheckNodeNetworkDestroy(&client),
		Steps: []resource.TestStep{
			{
				Config: testAccNodeNetworkIsolatedBridge(resourceName, node, iface, &noApply),
				Check:  resource.TestCheckResourceAttr(resourcePath, "apply", "false"),
			},
		},
	})
}

func TestAccProxmoxNodeNetwork_DualStackCIDRAndVlanAware(t *testing.T) {
	resourceName := "acc_" + acctest.RandStringFromCharSet(6, acctest.CharSetAlpha)
	resourcePath := "proxmox_node_network." + resourceName
	node := testAccNodeNetworkTargetNode()
	iface := testAccNodeNetworkIsolatedIface()
	var client *pveSDK.ClientNew

	resource.Test(t, resource.TestCase{
		PreCheck:          func() { testAccPreCheck(t) },
		ProviderFactories: testAccNodeNetworkProviderFactory(&client),
		CheckDestroy:      testAccCheckNodeNetworkDestroy(&client),
		Steps: []resource.TestStep{
			{
				Config: fmt.Sprintf(`
resource "proxmox_node_network" "%s" {
  node              = "%s"
  iface             = "%s"
  type              = "bridge"
  cidr              = "198.51.100.10/24"
  cidr6             = "fd00:99::10/64"
  autostart         = false
  bridge_vlan_aware = false
  comments          = "line one\nline two"
}
`, resourceName, node, iface),
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckResourceAttr(resourcePath, "cidr", "198.51.100.10/24"),
					resource.TestCheckResourceAttr(resourcePath, "address", "198.51.100.10"),
					resource.TestCheckResourceAttr(resourcePath, "netmask", "24"),
					resource.TestCheckResourceAttr(resourcePath, "cidr6", "fd00:99::10/64"),
					resource.TestCheckResourceAttr(resourcePath, "address6", "fd00:99::10"),
					resource.TestCheckResourceAttr(resourcePath, "netmask6", "64"),
					resource.TestCheckResourceAttr(resourcePath, "autostart", "false"),
					resource.TestCheckResourceAttr(resourcePath, "bridge_vlan_aware", "false"),
					resource.TestCheckResourceAttr(resourcePath, "comments", "line one\nline two"),
				),
			},
			{
				Config: fmt.Sprintf(`
resource "proxmox_node_network" "%s" {
  node              = "%s"
  iface             = "%s"
  type              = "bridge"
  cidr              = "198.51.100.20/25"
  cidr6             = "fd00:99::20/64"
  autostart         = true
  bridge_vlan_aware = true
}
`, resourceName, node, iface),
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckResourceAttr(resourcePath, "cidr", "198.51.100.20/25"),
					resource.TestCheckResourceAttr(resourcePath, "address", "198.51.100.20"),
					resource.TestCheckResourceAttr(resourcePath, "netmask", "25"),
					resource.TestCheckResourceAttr(resourcePath, "cidr6", "fd00:99::20/64"),
					resource.TestCheckResourceAttr(resourcePath, "autostart", "true"),
					resource.TestCheckResourceAttr(resourcePath, "bridge_vlan_aware", "true"),
					resource.TestCheckResourceAttr(resourcePath, "comments", ""),
				),
			},
			{
				// Disable bridge_vlan_aware and remove both IPv4 and IPv6 completely.
				Config: fmt.Sprintf(`
resource "proxmox_node_network" "%s" {
  node              = "%s"
  iface             = "%s"
  type              = "bridge"
  autostart         = false
  bridge_vlan_aware = false
}
`, resourceName, node, iface),
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckResourceAttr(resourcePath, "cidr", ""),
					resource.TestCheckResourceAttr(resourcePath, "address", ""),
					resource.TestCheckResourceAttr(resourcePath, "netmask", ""),
					resource.TestCheckResourceAttr(resourcePath, "cidr6", ""),
					resource.TestCheckResourceAttr(resourcePath, "address6", ""),
					resource.TestCheckResourceAttr(resourcePath, "netmask6", "0"),
					resource.TestCheckResourceAttr(resourcePath, "bridge_vlan_aware", "false"),
				),
			},
		},
	})
}

func TestAccProxmoxNodeNetwork_AddressAndNetmaskDocExample(t *testing.T) {
	resourceName := "acc_" + acctest.RandStringFromCharSet(6, acctest.CharSetAlpha)
	resourcePath := "proxmox_node_network." + resourceName
	node := testAccNodeNetworkTargetNode()
	iface := testAccNodeNetworkIsolatedIface()
	var client *pveSDK.ClientNew

	resource.Test(t, resource.TestCase{
		PreCheck:          func() { testAccPreCheck(t) },
		ProviderFactories: testAccNodeNetworkProviderFactory(&client),
		CheckDestroy:      testAccCheckNodeNetworkDestroy(&client),
		Steps: []resource.TestStep{
			{
				Config: fmt.Sprintf(`
resource "proxmox_node_network" "%s" {
  node     = "%s"
  iface    = "%s"
  type     = "bridge"
  address  = "198.51.100.30"
  netmask  = "255.255.255.0"
  comments = "doc example v1"
}
`, resourceName, node, iface),
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckResourceAttr(resourcePath, "address", "198.51.100.30"),
					resource.TestCheckResourceAttr(resourcePath, "cidr", "198.51.100.30/24"),
					resource.TestCheckResourceAttr(resourcePath, "comments", "doc example v1"),
				),
			},
			{
				// Updating an unrelated field must not send PVE's "24" prefix back as netmask.
				Config: fmt.Sprintf(`
resource "proxmox_node_network" "%s" {
  node     = "%s"
  iface    = "%s"
  type     = "bridge"
  address  = "198.51.100.30"
  netmask  = "255.255.255.0"
  comments = "doc example v2"
}
`, resourceName, node, iface),
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckResourceAttr(resourcePath, "address", "198.51.100.30"),
					resource.TestCheckResourceAttr(resourcePath, "cidr", "198.51.100.30/24"),
					resource.TestCheckResourceAttr(resourcePath, "comments", "doc example v2"),
				),
			},
			{
				// Switching from address+netmask to cidr works cleanly.
				Config: fmt.Sprintf(`
resource "proxmox_node_network" "%s" {
  node     = "%s"
  iface    = "%s"
  type     = "bridge"
  cidr     = "198.51.100.40/25"
  comments = "switched to cidr"
}
`, resourceName, node, iface),
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckResourceAttr(resourcePath, "cidr", "198.51.100.40/25"),
					resource.TestCheckResourceAttr(resourcePath, "address", "198.51.100.40"),
					resource.TestCheckResourceAttr(resourcePath, "netmask", "25"),
				),
			},
		},
	})
}

func TestAccProxmoxNodeNetwork_BondAndVlan(t *testing.T) {
	node := testAccNodeNetworkTargetNode()
	suffix := acctest.RandIntRange(9000, 9899)
	bridgeIface := fmt.Sprintf("vmbr%d", suffix)
	bondIface := fmt.Sprintf("bond%d", acctest.RandIntRange(90, 99))
	vlanID := acctest.RandIntRange(90, 99)
	vlanIface := fmt.Sprintf("vlan%d", vlanID)
	var client *pveSDK.ClientNew

	resource.Test(t, resource.TestCase{
		PreCheck:          func() { testAccPreCheck(t) },
		ProviderFactories: testAccNodeNetworkProviderFactory(&client),
		CheckDestroy:      testAccCheckNodeNetworkDestroy(&client),
		Steps: []resource.TestStep{
			{
				Config: fmt.Sprintf(`
resource "proxmox_node_network" "acc_bond" {
  node                  = "%s"
  iface                 = "%s"
  type                  = "bond"
  bond_mode             = "802.3ad"
  bond_xmit_hash_policy = "layer3+4"
  autostart             = false
  apply                 = false
}

resource "proxmox_node_network" "acc_bridge" {
  node      = "%s"
  iface     = "%s"
  type      = "bridge"
  autostart = false
  apply     = false
}

resource "proxmox_node_network" "acc_vlan" {
  node            = "%s"
  iface           = "%s"
  type            = "vlan"
  vlan_id         = %d
  vlan_raw_device = proxmox_node_network.acc_bridge.iface
  autostart       = false
  apply           = true
  depends_on      = [proxmox_node_network.acc_bond, proxmox_node_network.acc_bridge]
}
`, node, bondIface, node, bridgeIface, node, vlanIface, vlanID),
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckResourceAttr("proxmox_node_network.acc_bond", "bond_mode", "802.3ad"),
					resource.TestCheckResourceAttr("proxmox_node_network.acc_bond", "bond_xmit_hash_policy", "layer3+4"),
					resource.TestCheckResourceAttr("proxmox_node_network.acc_vlan", "vlan_id", fmt.Sprintf("%d", vlanID)),
					resource.TestCheckResourceAttr("proxmox_node_network.acc_vlan", "vlan_raw_device", bridgeIface),
				),
			},
			{
				// Remove bond_xmit_hash_policy from the bond and verify zero drift.
				Config: fmt.Sprintf(`
resource "proxmox_node_network" "acc_bond" {
  node      = "%s"
  iface     = "%s"
  type      = "bond"
  bond_mode = "802.3ad"
  autostart = false
  apply     = true
}

resource "proxmox_node_network" "acc_bridge" {
  node      = "%s"
  iface     = "%s"
  type      = "bridge"
  autostart = false
}

resource "proxmox_node_network" "acc_vlan" {
  node            = "%s"
  iface           = "%s"
  type            = "vlan"
  vlan_id         = %d
  vlan_raw_device = proxmox_node_network.acc_bridge.iface
  autostart       = false
}
`, node, bondIface, node, bridgeIface, node, vlanIface, vlanID),
				Check: resource.TestCheckResourceAttr("proxmox_node_network.acc_bond", "bond_xmit_hash_policy", ""),
			},
		},
	})
}

func TestAccProxmoxNodeNetwork_InvalidInputs(t *testing.T) {
	node := testAccNodeNetworkTargetNode()
	var client *pveSDK.ClientNew

	invalidCases := []struct {
		name      string
		config    string
		expectErr *regexp.Regexp
	}{
		{
			name: "invalid interface type",
			config: fmt.Sprintf(`
resource "proxmox_node_network" "bad" {
  node  = "%s"
  iface = "vmbr9801"
  type  = "vxlan"
}`, node),
			expectErr: regexp.MustCompile(`network interface type is invalid`),
		},
		{
			name: "bond with non-bondN name rejected at plan time",
			config: fmt.Sprintf(`
resource "proxmox_node_network" "bad" {
  node  = "%s"
  iface = "mybond"
  type  = "bond"
}`, node),
			expectErr: regexp.MustCompile(`must be named bondN`),
		},
		{
			name: "cidr conflicts with address and netmask",
			config: fmt.Sprintf(`
resource "proxmox_node_network" "bad" {
  node    = "%s"
  iface   = "vmbr9802"
  type    = "bridge"
  cidr    = "198.51.100.10/24"
  address = "198.51.100.10"
  netmask = "255.255.255.0"
}`, node),
			expectErr: regexp.MustCompile(`conflicts with`),
		},
		{
			name: "prefix-length netmask rejected",
			config: fmt.Sprintf(`
resource "proxmox_node_network" "bad" {
  node    = "%s"
  iface   = "vmbr9803"
  type    = "bridge"
  address = "198.51.100.10"
  netmask = "24"
}`, node),
			expectErr: regexp.MustCompile(`invalid IPv4 netmask`),
		},
		{
			name: "mtu below minimum rejected",
			config: fmt.Sprintf(`
resource "proxmox_node_network" "bad" {
  node  = "%s"
  iface = "vmbr9804"
  type  = "bridge"
  mtu   = 100
}`, node),
			expectErr: regexp.MustCompile(`expected mtu to be in the range`),
		},
		{
			name: "vlan_id out of range rejected",
			config: fmt.Sprintf(`
resource "proxmox_node_network" "bad" {
  node    = "%s"
  iface   = "vlan99"
  type    = "vlan"
  vlan_id = 5000
}`, node),
			expectErr: regexp.MustCompile(`expected vlan_id to be in the range`),
		},
		{
			name: "path traversal iface rejected",
			config: fmt.Sprintf(`
resource "proxmox_node_network" "bad" {
  node  = "%s"
  iface = "../vmbr0"
  type  = "bridge"
}`, node),
			expectErr: regexp.MustCompile(`network interface name may only contain`),
		},
		{
			name: "iface over 15 chars rejected",
			config: fmt.Sprintf(`
resource "proxmox_node_network" "bad" {
  node  = "%s"
  iface = "vmbr123456789012"
  type  = "bridge"
}`, node),
			expectErr: regexp.MustCompile(`at most 15 characters`),
		},
	}

	steps := make([]resource.TestStep, 0, len(invalidCases))
	for _, tc := range invalidCases {
		steps = append(steps, resource.TestStep{
			Config:      tc.config,
			PlanOnly:    true,
			ExpectError: tc.expectErr,
		})
	}

	resource.Test(t, resource.TestCase{
		PreCheck:          func() { testAccPreCheck(t) },
		ProviderFactories: testAccNodeNetworkProviderFactory(&client),
		Steps:             steps,
	})
}
