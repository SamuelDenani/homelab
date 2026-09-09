package apply

import (
	"context"

	"homelab/internal/compose"
	"homelab/internal/config"
)

func stubIdentity(string) (*config.Identity, error) {
	return &config.Identity{
		Domain:   "denanis.lan",
		LANCIDRs: []string{"192.168.0.0/16"},
		Roles:    map[string]config.Role{"casa": {}},
		Users:    map[string]config.User{"samuel": {Roles: []string{"casa"}}},
	}, nil
}

func stubSecrets(string) (config.Secrets, error) {
	return config.Secrets{"relatorios_token": "abc"}, nil
}

func stubResolveValid(context.Context, []string) (*compose.Config, error) {
	return &compose.Config{
		Secrets: []string{"relatorios_token"},
		Services: map[string]compose.Service{
			"caddy": {Name: "caddy", Networks: []string{"netA"}},
			"relatorios-semanais": {
				Name: "relatorios-semanais", Networks: []string{"netA"},
				Secrets: []string{"relatorios_token"},
				Labels: map[string]string{
					"homelab.exposure": "private", "homelab.roles": "casa",
					"homelab.port": "8080", "homelab.title": "Relatorios",
				},
			},
		},
	}, nil
}

// stubIdentityWithUnresolvablePassword is used only by
// TestApplyFailsWhenThePortalViewCannotBeBuilt: unlike stubIdentity, this
// user's password is a !secret reference, and the name it references
// ("senha_samuel") is deliberately absent from stubSecrets, so
// portalview.Build fails to resolve it. A separate stub, not a change to
// stubIdentity, so no existing test's meaning moves.
func stubIdentityWithUnresolvablePassword(string) (*config.Identity, error) {
	return &config.Identity{
		Domain:   "denanis.lan",
		LANCIDRs: []string{"192.168.0.0/16"},
		Roles:    map[string]config.Role{"casa": {}},
		Users: map[string]config.User{
			"samuel": {Password: config.SecretRef{Name: "senha_samuel"}, Roles: []string{"casa"}},
		},
	}, nil
}

func stubResolveInvalid(context.Context, []string) (*compose.Config, error) {
	return &compose.Config{Services: map[string]compose.Service{
		"caddy": {Name: "caddy", Networks: []string{"netA"}},
		"quebrado": {
			Name: "quebrado", Networks: []string{"netA"},
			Labels: map[string]string{"homelab.exposure": "private"},
		},
	}}, nil
}
