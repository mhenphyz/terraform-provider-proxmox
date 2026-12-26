package password

import (
	pveSDK "github.com/Telmate/proxmox-api-go/proxmox"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/schema"
)

func SDK(d *schema.ResourceData) *pveSDK.PamPassword {
	v, ok := d.Get(Root).(string)
	if !ok || v == "" {
		return nil
	}
	pw := pveSDK.PamPassword(v)
	return &pw
}
