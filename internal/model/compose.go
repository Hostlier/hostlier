package model

// BindMount refers to an existing path on the deployment server, never a CLI-local upload.
type BindMount struct {
	Source   string `json:"source" yaml:"source"`
	Mount    string `json:"mount" yaml:"mount"`
	ReadOnly bool   `json:"readOnly,omitempty" yaml:"readOnly,omitempty"`
}

// Network records shared bridge membership and portable peer discovery for a workload group.
type Network struct {
	Internal bool              `json:"internal,omitempty" yaml:"internal,omitempty"`
	Aliases  []string          `json:"aliases" yaml:"aliases"`
	Peers    map[string]string `json:"peers" yaml:"peers"`
}

// InternalNetworks disables Internet egress only when every declared network is isolated.
func InternalNetworks(p Project) bool {
	// Existing workloads without explicit shared networks retain their original routing policy.
	if len(p.Networks) == 0 {
		return false
	}
	// One externally connected network gives the group a default route, as in Compose.
	for _, network := range p.Networks {
		if !network.Internal { // Mixed internal and ordinary memberships may reach the Internet.
			return false
		}
	}
	return true
}
