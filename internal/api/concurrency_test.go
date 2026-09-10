package api

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
)

// blockingState e um fake de State cujo Status fica preso ate o teste
// mandar seguir, contando quantas chamadas estao dentro dele ao mesmo
// tempo. Ele ocupa exatamente o lugar onde, na producao (dockerState.Status,
// em cmd/homelab/state.go), a chamada viraria um `docker ps` seguido de um
// `docker inspect` de verdade — e o "seam" que este teste precisa, e ja
// existe: e o mesmo State que fakeState (server_test.go) usa para o resto
// deste pacote, so que aqui instrumentado para medir concorrencia em vez de
// so devolver uma resposta fixa. Nao foi preciso criar seam nenhum novo.
type blockingState struct {
	fakeState
	entered chan struct{} // recebe um sinal a cada entrada em Status, antes de travar
	release chan struct{} // o teste manda um valor aqui para destravar uma chamada presa
	current int32
	max     int32
}

func (b *blockingState) Status(name string) (Status, error) {
	n := atomic.AddInt32(&b.current, 1)
	for {
		antigo := atomic.LoadInt32(&b.max)
		if n <= antigo {
			break
		}
		if atomic.CompareAndSwapInt32(&b.max, antigo, n) {
			break
		}
	}
	b.entered <- struct{}{}
	<-b.release
	atomic.AddInt32(&b.current, -1)
	return Status{Name: name, State: "rodando", Health: "saudavel"}, nil
}

// TestStatusConcurrencyIsBoundedByCap prova que maxConcurrentDockerShellouts
// e um teto de verdade, nao so uma intencao no comentario: dispara mais
// chamadas simultaneas a GET /services/{name}/status do que o teto e confere
// que o pico de chamadas simultaneas dentro de Status — o seam que, na
// producao, e onde o `docker` de verdade seria chamado — nunca passa dele.
// Tambem confere que o pico CHEGA no teto, provando que o semaforo permite
// paralelismo ate ali, e nao esta serializando tudo por acidente (um
// semaforo de tamanho 1 escondido tambem "nunca passaria do teto de 2", so
// que por um motivo errado).
//
// Sem sleep nenhum em lugar nenhum - nem para sequenciar, nem para dar
// chance ao scheduler. A prova tem tres fases, cada uma dispara so o que a
// fase anterior ja confirmou ser seguro:
//
//  1. Dispara exatamente maxConcurrentDockerShellouts chamadas e BLOQUEIA
//     esperando todas entrarem em Status. Isto nunca trava, em nenhuma
//     implementacao (certa ou errada): o teto real so pode ser >= o
//     pretendido, nunca menor por acidente de um bug de excesso de
//     concorrencia (a classe de bug que este teste existe para pegar).
//     Nesse ponto, o semaforo do handler esta estruturalmente CHEIO: um
//     canal Go com buffer N nunca aceita o (N+1)-esimo envio sem um recebimento
//     antes - isso e garantia da linguagem, nao API observada por sorte de
//     tempo.
//  2. Dispara as chamadas EXTRAS (alem do teto) e da a elas uma chance
//     exaustiva - via runtime.Gosched() num loop bem grande, nunca via
//     relogio de parede - de provar que conseguiriam entrar em Status
//     apesar do semaforo cheio. Numa implementacao correta isso e
//     estruturalmente impossivel (ver o paragrafo acima) e o loop so
//     termina suas iteracoes sem achar nada; numa implementacao quebrada
//     (o bug que motivou este teste: o semaforo nao guarda a chamada
//     certa, ou tem um teto maior do que deveria) as goroutines extras nao
//     tem NENHUM obstaculo entre serem criadas e chamarem Status, entao
//     ceder o processador delibertadamente centenas de milhares de vezes e
//     mais do que suficiente para uma delas rodar e ser flagrada -
//     confirmado empiricamente rodando este teste repetidas vezes contra
//     mutacoes de verdade (ver task-12-report.md).
//  3. So entao libera todo mundo e confere o pico final, que nao pode ter
//     mudado desde a fase 2 numa implementacao correta.
func TestStatusConcurrencyIsBoundedByCap(t *testing.T) {
	const folga = 2 // quantas chamadas a mais do que o teto o teste dispara
	total := maxConcurrentDockerShellouts + folga

	b := &blockingState{
		entered: make(chan struct{}, total),
		release: make(chan struct{}, total),
	}
	h := NewServer(b, slog.New(slog.NewTextHandler(io.Discard, nil)))

	var wg sync.WaitGroup
	codigos := make(chan int, total)
	disparar := func() {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/services/relatorios/status", nil))
			codigos <- rec.Code
		}()
	}

	// Fase 1: so o teto, e espera bloqueante - nunca trava, como explicado
	// no comentario da funcao.
	for i := 0; i < maxConcurrentDockerShellouts; i++ {
		disparar()
	}
	for i := 0; i < maxConcurrentDockerShellouts; i++ {
		<-b.entered
	}
	picoNoTeto := atomic.LoadInt32(&b.max)
	if picoNoTeto != int32(maxConcurrentDockerShellouts) {
		t.Fatalf("pico ao atingir o teto = %d, queria exatamente %d: o semaforo nao esta permitindo paralelismo ate o teto", picoNoTeto, maxConcurrentDockerShellouts)
	}

	// Fase 2: as extras, com a chance exaustiva (sem relogio) de provar uma
	// violacao antes de qualquer vaga ser liberada.
	for i := 0; i < folga; i++ {
		disparar()
	}
	violou := false
	for i := 0; i < 200_000; i++ {
		select {
		case <-b.entered:
			violou = true
		default:
		}
		runtime.Gosched()
	}
	if violou {
		t.Fatalf("uma chamada extra entrou em Status antes de qualquer vaga ser liberada: o semaforo nao esta segurando as chamadas alem do teto de %d", maxConcurrentDockerShellouts)
	}
	if pico := atomic.LoadInt32(&b.max); pico != picoNoTeto {
		t.Fatalf("pico mudou de %d para %d so de dar chance ao scheduler, sem liberar nada: o semaforo nao esta segurando as chamadas alem do teto", picoNoTeto, pico)
	}

	// Fase 3: libera todo mundo. 'release' tem espaco para 'total' envios,
	// entao isto nunca trava mesmo antes das chamadas restantes comecarem a
	// esperar por ele.
	for i := 0; i < total; i++ {
		b.release <- struct{}{}
	}

	wg.Wait()
	close(codigos)
	for codigo := range codigos {
		if codigo != http.StatusOK {
			t.Errorf("codigo = %d, quer 200", codigo)
		}
	}

	if pico := atomic.LoadInt32(&b.max); pico > int32(maxConcurrentDockerShellouts) {
		t.Errorf("pico final de chamadas simultaneas a Status = %d, nunca podia passar de %d (maxConcurrentDockerShellouts)", pico, maxConcurrentDockerShellouts)
	}
	if restante := atomic.LoadInt32(&b.current); restante != 0 {
		t.Errorf("current = %d ao final, queria 0: sobrou chamada presa dentro de Status", restante)
	}
}
