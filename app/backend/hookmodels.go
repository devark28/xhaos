package backend

import (
	"github.com/devark28/xhaos/app/limit"
	"github.com/devark28/xhaos/app/provider"
)

// hookModels tells the hooks (package hook) which models are set up and what
// the limits say about them.
type hookModels struct {
	providers *provider.Store
	limits    *limit.Service
}

func (m hookModels) Has(ws, providerID, model string) bool {
	list, err := m.providers.List(ws)
	if err != nil {
		return false
	}
	for _, p := range list {
		if p.ID != providerID {
			continue
		}
		for _, name := range p.Models {
			if name == model {
				return true
			}
		}
	}
	return false
}

func (m hookModels) Blocked(ws, providerID, model string) string {
	if b := m.limits.Check(ws, providerID, model); b != nil {
		return b.Message
	}
	return ""
}
