package portal

import (
	"fmt"
	"sync"
	"testing"
	"time"
)

func TestLimiterAllowsUpToMaxThenBlocks(t *testing.T) {
	l := NewLimiter(3, time.Minute)
	for i := 0; i < 3; i++ {
		if !l.Allow("1.2.3.4") {
			t.Fatalf("tentativa %d foi bloqueada antes do limite", i+1)
		}
	}
	if l.Allow("1.2.3.4") {
		t.Error("a quarta tentativa deveria ser bloqueada")
	}
}

func TestLimiterIsPerKey(t *testing.T) {
	l := NewLimiter(1, time.Minute)
	l.Allow("1.2.3.4")
	if !l.Allow("5.6.7.8") {
		t.Error("um IP nao pode consumir a cota de outro")
	}
}

func TestLimiterForgetsAfterTheWindow(t *testing.T) {
	l := NewLimiter(1, time.Minute)
	agora := time.Now()
	l.Now = func() time.Time { return agora }
	l.Allow("1.2.3.4")
	if l.Allow("1.2.3.4") {
		t.Fatal("dentro da janela deveria bloquear")
	}
	l.Now = func() time.Time { return agora.Add(2 * time.Minute) }
	if !l.Allow("1.2.3.4") {
		t.Error("passada a janela, deveria liberar")
	}
}

func TestLimiterIsSafeUnderConcurrency(t *testing.T) {
	// O handler de login e chamado de varias goroutines do net/http.
	l := NewLimiter(1000, time.Minute)
	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); l.Allow("1.2.3.4") }()
	}
	wg.Wait()
}

// TestLimiterEvictsExpiredWindowsWhenTheMapGrows fecha o vazamento de
// memoria do design original: cada chave distinta ganhava uma entrada em
// l.windows que nunca era removida, uma alocacao permanente por cliente
// pela vida inteira do processo. Num Pi de 1GB com orcamento de ~64MB para
// o portal inteiro, isso e um vazamento com gatilho externo — qualquer um
// que bata em /login de enderecos diferentes cresce o mapa para sempre,
// sem precisar de credencial nenhuma. Este teste falha sem a varredura:
// ele forca o mapa a crescer alem do limiar, avanca o relogio (injetado,
// sem sleep) para alem da janela, dispara mais uma chamada, e exige que o
// mapa tenha encolhido.
func TestLimiterEvictsExpiredWindowsWhenTheMapGrows(t *testing.T) {
	l := NewLimiter(1, time.Minute)
	agora := time.Now()
	l.Now = func() time.Time { return agora }

	for i := 0; i <= evictionThreshold; i++ {
		l.Allow(fmt.Sprintf("10.0.%d.%d", i/256, i%256))
	}
	antes := len(l.windows)
	if antes <= evictionThreshold {
		t.Fatalf("len(l.windows) = %d, quer mais que %d (evictionThreshold) para o teste ter sentido", antes, evictionThreshold)
	}

	l.Now = func() time.Time { return agora.Add(2 * time.Minute) }
	l.Allow("chave-nova-depois-da-janela")

	depois := len(l.windows)
	if depois >= antes {
		t.Errorf("len(l.windows) = %d depois da varredura, quer menor que %d (antes) — a limpeza deveria ter removido as janelas ja expiradas", depois, antes)
	}
}
