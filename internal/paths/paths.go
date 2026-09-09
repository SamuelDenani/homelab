// Package paths holds every filesystem location the homelab control plane
// touches. Nothing else in the codebase may hardcode these strings.
package paths

const (
	EtcDir = "/etc/homelab"
	RunDir = "/run/homelab"

	ComposeFile    = EtcDir + "/compose.yml"
	ComposeDevFile = EtcDir + "/compose.dev.yml"
	IdentityFile   = EtcDir + "/homelab.yml"
	SecretsFile    = EtcDir + "/secrets.yml"
	CaddyFile      = EtcDir + "/Caddyfile"

	SecretsDir = RunDir + "/secrets"
	PortalView = RunDir + "/portal.json"
	Socket     = RunDir + "/homelabd.sock"
	ApplyLock  = RunDir + "/apply.lock"

	ComposeProject = "homelab"
)
