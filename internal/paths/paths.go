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
	// CaddyDir exists so the generated file lives in a directory that can be
	// bind-mounted as a whole. A bind mount of a FILE pins the inode, and Apply
	// installs by rename, which replaces it: the container would keep reading
	// the old config forever, with both the apply and the reload reporting
	// success. Measured on the VM — file mount stays on the old content, dir
	// mount picks up the new one.
	//
	// A subdirectory, not EtcDir itself, because secrets.yml lives in EtcDir
	// and must never be visible inside the caddy container.
	CaddyDir  = EtcDir + "/caddy"
	CaddyFile = CaddyDir + "/Caddyfile"

	SecretsDir = RunDir + "/secrets"
	// ViewDir exists for the same reason CaddyDir does: Write installs the
	// view by rename, and a bind mount of a FILE pins the inode — the
	// container would read the original forever. The whole directory gets
	// mounted, so the view needs one that does not also contain secrets/.
	ViewDir    = RunDir + "/view"
	PortalView = ViewDir + "/portal.json"
	Socket     = RunDir + "/homelabd.sock"
	ApplyLock  = RunDir + "/apply.lock"

	ComposeProject = "homelab"
)
