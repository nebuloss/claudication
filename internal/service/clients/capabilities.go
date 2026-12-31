package clients

// Capability is one class a client's own agent may be granted on the gateway's
// MCP server (docs/design-mcp.md): a permission group, not a single tool. Each
// gathers the write tools for one domain of the client; the read tools of that
// domain, and the observe tools, need no grant. The operator grants each per
// client (store.Client.AgentGrants); the MCP server gates every write tool on
// its class (internal/httpapi/agent).
//
// Key is the stable id stored in client_grants and sent on the wire; Label is
// the short noun the UI shows and Desc its one line. Renaming a label is a
// display change only — the key never moves, so a grant outlives a rename.
type Capability struct {
	Key   string
	Label string
	Desc  string
}

// Capabilities are the grantable classes, in the order the UI lists them. A
// class, not a tool, so the set stays small as tools multiply: an operator
// grants a run's orchestrator the spend class without also letting it change
// the client's models or config. Keys are stable; the labels are action
// phrases the card shows, worded as what the agent may do.
var Capabilities = []Capability{
	{Key: "models", Label: "Change its model names", Desc: "Rebind its model names, add and remove names of its own, and switch its naming mode — only to models it is allowed."},
	{Key: "config", Label: "Update its config files", Desc: "Make the one-line command that rewrites its configuration where it runs."},
	{Key: "chats", Label: "Rename its chats", Desc: "Rename its conversations."},
	{Key: "spend", Label: "Limit its spending", Desc: "Cap the token spend of its sessions and of a run — the fleet it drives across machines."},
	{Key: "prefs", Label: "Change its request options", Desc: "Toggle its request-shaping options: whether the gateway names its chats, and image-fit."},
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
