package syncer

import (
	"time"

	"github.com/Coop25/eve-mcp/internal/perms"
)

// corporationEndpoints are the corporation.
var corporationEndpoints = []Endpoint{
	{Name: rolesDoc, Label: "Roles", Group: GroupCorporation, Option: perms.Corporation, Every: time.Hour,
		Scope: "esi-characters.read_corporation_roles.v1", Fetch: characterDoc[Roles]("/characters/%d/roles")},
}
