package clients

// Capability is one thing a client's own agent may be allowed to do through the
// gateway's MCP server beyond reading. The operator grants each per client
// (store.Client.AgentGrants); the MCP server gates each write tool on one
// (internal/httpapi/agent), and the admin UI shows them as the client's "MCP
// authorization". The read tools need none.
//
// Key is the stable id stored in client_grants and sent on the wire; Label is
// the short noun the UI shows and Desc its one line. Renaming a label is a
// display change only — the key never moves, so a grant outlives a rename.
type Capability struct {
	Key   string
	Label string
	Desc  string
}

// Capabilities are the grantable capabilities, in the order the UI lists them.
// Finer than one "manage" switch so an operator grants exactly what a client's
// agent needs: an orchestrator that budgets a fleet (Budgets) need not also be
// let rewrite the client's models (Bindings, Names) or its config (Config).
var Capabilities = []Capability{
	{Key: "bindings", Label: "Bindings", Desc: "Bind one of its model names to another model or target."},
	{Key: "names", Label: "Names", Desc: "Add and remove model names of its own."},
	{Key: "config", Label: "Config", Desc: "Make the one-line command that rewrites its configuration where it runs."},
	{Key: "budgets", Label: "Budgets", Desc: "Set token ceilings on its sessions and on a run — the fleet it drives across machines."},
}

// Cap returns the capability with this key, and whether there is one.
func Cap(key string) (Capability, bool) {
	for _, c := range Capabilities {
		if c.Key == key {
			return c, true
		}
	}
	return Capability{}, false
}

// ValidCapability reports whether key names a capability.
func ValidCapability(key string) bool {
	_, ok := Cap(key)
	return ok
}
