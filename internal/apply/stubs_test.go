package apply

import (
	"context"

	"homelab/internal/compose"
	"homelab/internal/config"
)

func stubIdentity(string) (*config.Identity, error) {
	return &config.Identity{
		Domain:   "example.test",
		LANCIDRs: []string{"192.0.2.0/24"},
		Roles:    map[string]config.Role{"staff": {}},
		Users:    map[string]config.User{"alice": {Roles: []string{"staff"}}},
	}, nil
}

func stubResolveValid(context.Context, []string) (*compose.Config, error) {
	return &compose.Config{
		Services: map[string]compose.Service{
			"caddy": {Name: "caddy", Networks: []string{"netA"}},
			"sample-app": {
				Name: "sample-app", Networks: []string{"netA"},
				Labels: map[string]string{
					"homelab.exposure": "private", "homelab.roles": "staff",
					"homelab.port": "8080", "homelab.title": "Sample App",
				},
			},
		},
	}, nil
}

func stubResolveInvalid(context.Context, []string) (*compose.Config, error) {
	return &compose.Config{Services: map[string]compose.Service{
		"caddy": {Name: "caddy", Networks: []string{"netA"}},
		"broken": {
			Name: "broken", Networks: []string{"netA"},
			Labels: map[string]string{"homelab.exposure": "private"},
		},
	}}, nil
}
