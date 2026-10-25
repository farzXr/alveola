//go:build integration

package pg

import (
	"context"
	"errors"
	"io"
	"net"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"alveola/internal/platform/config"
	"alveola/internal/platform/testkit"
)

// blackholeProxy — TCP-посредник к PostgreSQL, умеющий «уронить узел»:
// после freeze байты в обе стороны больше не передаются, а соединения
// не закрываются — так ведут себя соединения к экземпляру на отказавшем
// узле (ни FIN, ни RST). Новые соединения после freeze принимаются и так
// же молчат.
type blackholeProxy struct {
	ctx    context.Context
	ln     net.Listener
	target string
	frozen atomic.Bool
	mu     sync.Mutex
	conns  []net.Conn
	errs   []error // ошибки посредника; тест проверяет, что их нет
}

func newBlackholeProxy(t *testing.T, target string) *blackholeProxy {
	t.Helper()
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	p := &blackholeProxy{ctx: t.Context(), ln: ln, target: target}
	t.Cleanup(func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		p.note(ln.Close())
		for _, c := range p.conns {
			p.note(c.Close())
		}
		require.Empty(t, p.errs)
	})
	go p.serve()
	return p
}

// note запоминает ошибку закрытия, кроме повторного закрытия: соединение
// закрывает и копирование, когда другая сторона его уже закрыла.
func (p *blackholeProxy) note(err error) {
	if err != nil && !errors.Is(err, net.ErrClosed) {
		p.errs = append(p.errs, err)
	}
}

func (p *blackholeProxy) serve() {
	for {
		in, err := p.ln.Accept()
		if err != nil {
			return
		}
		out, err := (&net.Dialer{}).DialContext(p.ctx, "tcp", p.target)
		p.mu.Lock()
		if err != nil {
			// Тест закончился (контекст отменён) — не ошибка посредника.
			if p.ctx.Err() == nil {
				p.errs = append(p.errs, err)
			}
			p.note(in.Close())
			p.mu.Unlock()
			continue
		}
		p.conns = append(p.conns, in, out)
		p.mu.Unlock()
		go p.pipe(out, in)
		go p.pipe(in, out)
	}
}

// pipe копирует src → dst, пока посредник не заморожен; после freeze
// прочитанное отбрасывается, соединение остаётся открытым.
func (p *blackholeProxy) pipe(dst io.Writer, src io.Reader) {
	buf := make([]byte, 32<<10)
	for {
		n, err := src.Read(buf)
		if err != nil {
			return
		}
		if p.frozen.Load() {
			continue
		}
		if _, err := dst.Write(buf[:n]); err != nil {
			return
		}
	}
}

// TestPool_PingResetsAfterBlackhole — отказ узла главного экземпляра:
// после первого неудачного Ping в пуле не остаётся простаивающих
// соединений к «пропавшему» серверу, и следующий Ping идёт новым
// соединением, а не забирает следующее зависшее.
func TestPool_PingResetsAfterBlackhole(t *testing.T) {
	t.Parallel()
	db := testkit.PostgresDatabase(t)
	u, err := url.Parse(db.AppDSN)
	require.NoError(t, err)
	proxy := newBlackholeProxy(t, u.Host)
	u.Host = proxy.ln.Addr().String()

	pool, closePool, err := New(t.Context(), config.PG{DSN: config.Secret(u.String()), MaxConns: 8})
	require.NoError(t, err)
	t.Cleanup(closePool)

	// Восемь простаивающих соединений — как у пода под нагрузкой.
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			_, err := pool.pool.Exec(t.Context(), "SELECT pg_sleep(0.2)")
			require.NoError(t, err)
		})
	}
	wg.Wait()
	require.EqualValues(t, 8, pool.pool.Stat().IdleConns())

	proxy.frozen.Store(true)

	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	require.Error(t, pool.Ping(ctx), "сервер «пропал» — Ping не проходит")

	// Сброс закрыл все простаивающие соединения разом.
	require.Zero(t, pool.pool.Stat().IdleConns())
}

// TestPool_DialTimeoutAfterBlackhole — новое соединение к «пропавшему»
// серверу не ждёт исчерпания повторов SYN: установка ограничена
// dialTimeout, даже когда контекст запроса длинный. Иначе подключения,
// начатые до переключения на реплику, держат места в пуле минутами.
func TestPool_DialTimeoutAfterBlackhole(t *testing.T) {
	t.Parallel()
	db := testkit.PostgresDatabase(t)
	u, err := url.Parse(db.AppDSN)
	require.NoError(t, err)
	proxy := newBlackholeProxy(t, u.Host)
	u.Host = proxy.ln.Addr().String()

	pool, closePool, err := New(t.Context(), config.PG{DSN: config.Secret(u.String()), MaxConns: 2})
	require.NoError(t, err)
	t.Cleanup(closePool)
	pool.pool.Reset() // без простаивающих: следующий Ping подключается заново

	proxy.frozen.Store(true)

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	start := time.Now()
	require.Error(t, pool.Ping(ctx))
	require.Less(t, time.Since(start), dialTimeout+3*time.Second,
		"установка соединения ограничена dialTimeout, а не контекстом запроса")
}
