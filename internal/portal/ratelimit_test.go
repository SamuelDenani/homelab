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

// TestLimiterSweepsAtMostOncePerWindow fecha uma falha que a varredura por
// si so nao cobre: sem um limite de frequencia, o gatilho "len(l.windows) >
// evictionThreshold" volta a disparar em toda chamada a Allow depois que o
// mapa cruza o limiar — e numa enchente sustentada de chaves distintas
// todas ainda ativas (nada expirado ainda), evictExpired nao remove nada em
// nenhuma dessas passadas. Isso transforma cada tentativa de login numa
// varredura O(n) inteira com l.mu preso, exatamente a carga que a varredura
// deveria proteger o Pi de sofrer. O teste conta varreduras de verdade
// (l.sweepCount), nao infere pelo tamanho do mapa, porque so pelo tamanho
// nao da pra distinguir "varreu e nao achou nada pra remover" de "nem
// varreu".
func TestLimiterSweepsAtMostOncePerWindow(t *testing.T) {
	l := NewLimiter(1, time.Minute)
	agora := time.Now()
	l.Now = func() time.Time { return agora }

	for i := 0; i <= evictionThreshold; i++ {
		l.Allow(fmt.Sprintf("10.1.%d.%d", i/256, i%256))
	}
	varridas := l.sweepCount
	if varridas == 0 {
		t.Fatalf("sweepCount = 0 ao cruzar o limiar, quer pelo menos 1 varredura para o teste ter sentido")
	}

	// Relogio ainda parado na mesma janela: uma enchente de chamadas
	// adicionais, todas com o mapa acima do limiar, nao pode disparar
	// varredura nova nenhuma.
	for i := 0; i < 500; i++ {
		l.Allow(fmt.Sprintf("enchente-%d", i))
	}
	if l.sweepCount != varridas {
		t.Errorf("sweepCount = %d depois da enchente, quer %d — nao pode varrer de novo antes de passar uma janela inteira desde a ultima varredura", l.sweepCount, varridas)
	}

	// Passada uma janela inteira desde a ultima varredura, uma nova chamada
	// acima do limiar tem de varrer de novo — o limite de frequencia nao
	// pode virar "varre uma vez na vida".
	l.Now = func() time.Time { return agora.Add(2 * time.Minute) }
	l.Allow("chave-de-depois-da-janela")
	if l.sweepCount != varridas+1 {
		t.Errorf("sweepCount = %d apos passar a janela, quer %d — a varredura tem de se rearmar depois de um Window inteiro", l.sweepCount, varridas+1)
	}
}
