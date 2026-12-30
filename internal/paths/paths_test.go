package paths

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestPathsAreAbsoluteAndUnderTheirRoots(t *testing.T) {
	cases := []struct {
		name, got, wantRoot string
	}{
		{"ComposeFile", ComposeFile, EtcDir},
		{"ComposeDevFile", ComposeDevFile, EtcDir},
		{"IdentityFile", IdentityFile, EtcDir},
		{"CaddyFile", CaddyFile, EtcDir},
		{"Socket", Socket, RunDir},
	}
	for _, c := range cases {
		if !filepath.IsAbs(c.got) {
			t.Errorf("%s = %q, quer caminho absoluto", c.name, c.got)
		}
		if !strings.HasPrefix(c.got, c.wantRoot+"/") {
			t.Errorf("%s = %q, quer prefixo %q", c.name, c.got, c.wantRoot)
		}
	}
}

func TestComposeProjectIsHomelab(t *testing.T) {
	if ComposeProject != "homelab" {
		t.Errorf("ComposeProject = %q, quer \"homelab\"", ComposeProject)
	}
}

func TestVarDir(t *testing.T) {
	t.Setenv("HOMELAB_ROOT", "")
	if VarDir() != "/var/lib/homelab" || AppsFile() != "/var/lib/homelab/apps.yml" {
		t.Errorf("default: %q, %q", VarDir(), AppsFile())
	}
	t.Setenv("HOMELAB_ROOT", "/srv/homelab/")
	if VarDir() != "/srv/homelab" || AppsFile() != "/srv/homelab/apps.yml" {
		t.Errorf("moved: %q, %q", VarDir(), AppsFile())
	}
}
