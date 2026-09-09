// Command homelab is both the control-plane daemon (`homelab daemon`, run by
// systemd) and the operator CLI (every other subcommand, aliased homelabctl).
//
// The CLI deliberately never wraps `docker compose`. For dry runs, bringing up
// a subset, --no-deps or profiles, use docker compose directly — wrapping it
// would recreate the very problem that made adopting Compose worthwhile.
package main

import (
	"fmt"
	"os"

	"homelab/internal/paths"
)

func usage() string {
	return `homelab — plano de controle do homelab

  homelab daemon                          roda o control plane (systemd)
  homelab validate                        valida a config sem aplicar nada
  homelab apply                           forca um ciclo completo
  homelab status                          estado de cada servico
  homelab logs <servico> [--follow]       tail do log de um servico
  homelab image import <url|file> --as <ref> [--sha256 <digest>]

Flags globais:
  --dev    inclui o overlay compose.dev.yml e permite ` + "`build:`" + `

Para dry run e subir um subconjunto, use o docker compose diretamente:
  docker compose -p homelab -f ` + paths.ComposeFile + ` config
  docker compose -p homelab -f ` + paths.ComposeFile + ` up <servico> --no-deps
`
}

func composeFiles(dev bool) []string {
	if dev {
		return []string{paths.ComposeFile, paths.ComposeDevFile}
	}
	return []string{paths.ComposeFile}
}

func main() {
	if err := dispatch(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "erro:", err)
		os.Exit(1)
	}
}

func dispatch(args []string) error {
	if len(args) == 0 {
		fmt.Print(usage())
		return nil
	}
	// A flag global so vale antes do subcomando. Varrer args inteiro engoliria
	// um `--dev` que fosse argumento legitimo de um subcomando, e o erro
	// resultante nao teria relacao com a causa.
	dev := false
	for len(args) > 0 && args[0] == "--dev" {
		dev = true
		args = args[1:]
	}
	rest := args
	if len(rest) == 0 {
		fmt.Print(usage())
		return nil
	}
	switch rest[0] {
	case "daemon":
		return runDaemon(dev)
	case "validate":
		return runValidate(dev)
	case "apply":
		return runApply(dev)
	case "status":
		return runStatus()
	case "logs":
		return runLogs(rest[1:])
	case "image":
		return runImage(rest[1:])
	case "help", "-h", "--help":
		fmt.Print(usage())
		return nil
	default:
		return fmt.Errorf("subcomando desconhecido %q. Rode `homelab help`", rest[0])
	}
}
