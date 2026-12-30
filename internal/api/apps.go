package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"homelab/internal/manifest"
)

// Ask is all that a command may bring besides the name of the app.
type Ask struct {
	Snapshot string `json:"snapshot,omitempty"` // the name of a copy, for restore
	Yes      bool   `json:"yes,omitempty"`
	Commit   string `json:"commit,omitempty"` // of the main, that somebody says to run already, for adopt
}

// Apps runs the commands of the apps.
type Apps interface {
	// Start gets a command ready, and run does it, giving each line of its
	// output to say. It does not end with the client: only Cancel, with the id
	// of the run, or the end of the daemon cut it short.
	Start(command, app string, ask Ask) (id string, run func(say func(line string)) error, err error)
	Cancel(id string) bool
}

// ErrStopping is the daemon on its way out.
var ErrStopping = errors.New("o servico esta parando")

// RunHeader has the id of the run, for whoever wants to cancel it.
const RunHeader = "Homelab-Run"

// Line is what the answer to a command is made of, one for each line of its
// output. Only the last one is Done, with the reason if it did not work. An
// answer without that one means that the service stopped halfway.
type Line struct {
	Line  string `json:"line,omitempty"`
	Done  bool   `json:"done,omitempty"`
	Error string `json:"error,omitempty"`
}

const maxAsk = 4 << 10 // bytes

// commands says which fields each one takes.
var commands = map[string]struct{ snapshot, yes, commit bool }{
	"adopt":    {yes: true, commit: true},
	"deploy":   {},
	"rollback": {},
	"resume":   {},
	"restore":  {snapshot: true, yes: true},
}

func appRoutes(mux *http.ServeMux, apps Apps) {
	for command, takes := range commands {
		mux.HandleFunc("POST /apps/{app}/"+command, func(w http.ResponseWriter, r *http.Request) {
			app := r.PathValue("app")
			ask, err := readAsk(r.Body)
			switch {
			case !manifest.HostLabel.MatchString(app):
				err = errors.New("isso nao e a chave de um app")
			case err != nil:
			case ask.Snapshot != "" && !takes.snapshot, ask.Yes && !takes.yes, ask.Commit != "" && !takes.commit:
				err = errors.New("o comando " + command + " nao aceita esse campo")
			case ask.Snapshot == "" && takes.snapshot:
				err = errors.New("falta o nome da copia")
			}
			if err != nil {
				http.Error(w, "pedido recusado: "+err.Error(), http.StatusBadRequest)
				return
			}
			id, run, err := apps.Start(command, app, ask)
			if err != nil {
				http.Error(w, err.Error(), http.StatusServiceUnavailable)
				return
			}
			w.Header().Set("Content-Type", "application/x-ndjson")
			w.Header().Set(RunHeader, id)
			w.WriteHeader(http.StatusOK)
			client := http.NewResponseController(w)
			gone := client.Flush() != nil // the id is out before anything starts
			send := func(l Line) {
				if gone {
					return
				}
				// One that stopped reading must not hold the deploy.
				_ = client.SetWriteDeadline(time.Now().Add(10 * time.Second))
				gone = json.NewEncoder(w).Encode(l) != nil || client.Flush() != nil
			}
			last := Line{Done: true}
			if err := run(func(line string) { send(Line{Line: line}) }); err != nil {
				last.Error = err.Error()
			}
			send(last)
		})
	}
	mux.HandleFunc("DELETE /runs/{id}", func(w http.ResponseWriter, r *http.Request) {
		if !apps.Cancel(r.PathValue("id")) {
			http.Error(w, "nada com esse id esta rodando", http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
}

// readAsk refuses anything it does not know, so that nobody believes to have
// asked for more than what will be done.
func readAsk(body io.Reader) (ask Ask, err error) {
	in := json.NewDecoder(io.LimitReader(body, maxAsk))
	in.DisallowUnknownFields()
	if err := in.Decode(&ask); errors.Is(err, io.EOF) {
		return ask, nil
	} else if err != nil {
		return ask, errors.New("o corpo tem algo desconhecido")
	}
	if _, err := in.Token(); !errors.Is(err, io.EOF) {
		return ask, errors.New("o corpo tem mais de um objeto")
	}
	return ask, nil
}
