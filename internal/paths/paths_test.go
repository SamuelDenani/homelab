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
		{"SecretsFile", SecretsFile, EtcDir},
		{"CaddyFile", CaddyFile, EtcDir},
		{"SecretsDir", SecretsDir, RunDir},
		{"PortalView", PortalView, RunDir},
		{"Socket", Socket, RunDir},
		{"SessionKeyFile", SessionKeyFile, DockerSecretsDir},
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
