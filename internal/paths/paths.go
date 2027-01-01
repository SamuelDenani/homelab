// Package paths holds every filesystem location the homelab control plane
// touches. Nothing else in the codebase may hardcode these strings.
package paths

import (
	"os"
	"path/filepath"
)

const (
	EtcDir = "/etc/homelab"
	RunDir = "/run/homelab"

	ComposeFile    = EtcDir + "/compose.yml"
	ComposeDevFile = EtcDir + "/compose.dev.yml"
	IdentityFile   = EtcDir + "/homelab.yml"
	// CaddyDir exists so the generated file lives in a directory that can be
	// bind-mounted as a whole. A bind mount of a FILE pins the inode, and Apply
	// installs by rename, which replaces it: the container would keep reading
	// the old config forever, with both the apply and the reload reporting
	// success. Measured on the VM — file mount stays on the old content, dir
	// mount picks up the new one.
	//
	// A subdirectory, not EtcDir itself, so that the caddy container sees
	// nothing but its own config.
	CaddyDir  = EtcDir + "/caddy"
	CaddyFile = CaddyDir + "/Caddyfile"

	// SocketDir exists for the same reason CaddyDir does. api.Listen unlinks
	// and recreates the socket on every start, so a bind mount of the socket
	// file would pin a dead inode; a client container mounts this directory.
	SocketDir = RunDir + "/sock"
	Socket    = SocketDir + "/homelabd.sock"
	ApplyLock = RunDir + "/apply.lock"

	ComposeProject = "homelab"
)

// VarDir holds what is kept about the apps: their code, the state of each
// deploy and the list of which ones run here. HOMELAB_ROOT moves it, for a
// machine where nobody has created the default one, which takes root.
func VarDir() string {
	if root := os.Getenv("HOMELAB_ROOT"); root != "" {
		return filepath.Clean(root)
	}
	return "/var/lib/homelab"
}

// CatalogDir holds the one file that tells how each app is, and is all that an
// app may ever see of VarDir. Who mounts it holds the folder itself, so it is
// made once and never again.
func CatalogDir() string { return filepath.Join(VarDir(), "catalog") }

func AppsFile() string { return filepath.Join(VarDir(), "apps.yml") }
