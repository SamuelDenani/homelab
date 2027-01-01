// Command homelab is both the control-plane daemon (`homelab daemon`, run by
// systemd) and the operator CLI (every other subcommand, aliased homelabctl).
//
// The CLI deliberately never wraps `docker compose`. For dry runs, bringing up
// a subset, --no-deps or profiles, use docker compose directly — wrapping it
// would recreate the very problem that made adopting Compose worthwhile.
package main

import (
	"errors"
	"fmt"
	"os"

	"homelab/internal/paths"
)

func usage() string {
	return `homelab — plano de controle do homelab

  homelab check <pasta>                   diz se um app esta pronto para o homelab
                [--apps <arquivo> --app <chave>]  cobra so o que a lista de apps nao libera
  homelab check --apps <arquivo>          valida a lista de apps
  homelab adopt <app> [--yes] [--commit <sha>] [--apps <arquivo>]  compara o app que ja roda com o repo dele, e com --yes passa a cuidar dele
  homelab adopt <app> --undo              esquece o app, que continua no ar
  homelab deploy <app> [--apps <arquivo>] sobe a main do repo do app, e volta sozinho se ela falhar
  homelab rollback <app> [--apps <arquivo>]  volta para a versao anterior e deixa o app parado nela
  homelab resume <app>                    libera o deploy de um app parado
  homelab follow [--apps <arquivo>]       lista os apps, e quais sobem a main sozinhos
  homelab follow <app> [--off]            liga, ou desliga, subir a main sozinha quando o CI fica verde
  homelab follow --once [--list <dono/nome> --list-path <arquivo>]  faz uma rodada so e sai
  homelab route [--apps <arquivo>]        lista o endereco de cada app, e por que um nao tem
  homelab route <app> [--off]             confere o endereco do app de novo e escreve se faltar, ou tira e deixa fora
  homelab remove <app> [--yes] [--apps <arquivo>]  diz o que sairia e o que ficaria, e com --yes tira o app desta maquina
  homelab snapshots <app>                 lista as copias dos dados de um app
  homelab restore <app> <copia> [--yes] [--apps <arquivo>]  volta os dados de uma copia, sem mudar a versao
  homelab daemon [--list <dono/nome> --list-path <arquivo>]  roda o control plane (systemd), e com --list segue os apps ligados
  homelab version                         o commit deste comando e o do servico
  homelab self-update [<commit>]          leva o servico para a main do homelab, ou para um commit dela, com CI verde
  homelab self-update --previous          volta o servico para o homelab de antes
  homelab validate                        valida a config sem aplicar nada
  homelab apply                           forca um ciclo completo
  homelab status                          como esta cada app, e depois cada servico do compose.yml
  homelab logs <app> [<service>] [--follow]  o log de um app, ou de um servico do compose.yml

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
		if !errors.Is(err, errNotReady) {
			fmt.Fprintln(os.Stderr, "erro:", err)
		}
		os.Exit(1)
	}
}

func dispatch(args []string) error {
	if len(args) == 0 {
		fmt.Print(usage())
		return nil
	}
	// The global flag only counts before the subcommand. Sweeping the whole
	// args slice would swallow a `--dev` that was actually a legitimate
	// argument of some subcommand, and the resulting error would have no
	// relation to the real cause.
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
	// validate/apply/status take no arguments of their own. Without
	// this guard, `homelab apply --dev` would silently discard --dev here
	// (it is not "--dev" at args[0] anymore, so the leading-strip above
	// never sees it, and none of these three cases forward rest[1:] anywhere)
	// and run without the dev overlay — a flag that changes behavior must
	// never be swallowed quietly, the same principle behind rejecting an
	// unknown `logs` flag.
	switch rest[0] {
	case "validate", "apply", "status", "version":
		if len(rest) > 1 {
			return fmt.Errorf("`homelab %s` nao aceita argumentos, recebeu %q. A flag global --dev vem antes do subcomando: `homelab --dev %s`", rest[0], rest[1], rest[0])
		}
	}
	switch rest[0] {
	case "check":
		return runCheck(rest[1:])
	case "adopt":
		return runAdopt(rest[1:])
	case "deploy":
		return runDeploy(rest[1:])
	case "rollback":
		return runRollback(rest[1:])
	case "resume":
		return runResume(rest[1:])
	case "snapshots":
		return runSnapshots(rest[1:])
	case "restore":
		return runRestore(rest[1:])
	case "remove":
		return runRemove(rest[1:])
	case "daemon":
		from, extra, err := parseListSource(rest[1:])
		if err != nil {
			return err
		}
		if len(extra) > 0 {
			return fmt.Errorf("`homelab daemon` so aceita --list e --list-path, recebeu %q. A flag global --dev vem antes do subcomando: `homelab --dev daemon`", extra[0])
		}
		return runDaemon(dev, from)
	case "follow":
		return runFollow(rest[1:])
	case "route":
		return runRoute(rest[1:])
	case "version":
		return runVersion()
	case "self-update":
		return runSelfUpdate(rest[1:])
	case "validate":
		return runValidate(dev)
	case "apply":
		return runApply(dev)
	case "status":
		return runStatus()
	case "logs":
		return runLogs(rest[1:])
	case "help", "-h", "--help":
		fmt.Print(usage())
		return nil
	default:
		return fmt.Errorf("subcomando desconhecido %q. Rode `homelab help`", rest[0])
	}
}
