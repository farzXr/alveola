package httpin

import (
	"errors"
	"net"
	"net/netip"
	"time"

	"github.com/pires/go-proxyproto"
)

// proxyHeaderTimeout — предел ожидания заголовка PROXY от балансировщика.
const proxyHeaderTimeout = 5 * time.Second

// ErrNoTrustedProxies — протокол PROXY включён без доверенных сетей: все
// соединения были бы отвергнуты.
var ErrNoTrustedProxies = errors.New("httpin: provisioning.proxy_protocol без http.trusted_proxies")

// ProxyListener — обёртка слушателя протоколом PROXY (v1 и v2):
// балансировщик пропускает TLS без терминации (Traefik, TCP с пропуском
// TLS), и без заголовка PROXY приложение видело бы адресом клиента адрес
// пода балансировщика — предел частоты по подсети (10f/01) действовал бы
// на весь парк устройств сразу.
//
// Заголовок обязателен от доверенных сетей (http.trusted_proxies) и
// запрещён от остальных: иначе клиент, обратившийся к поду напрямую,
// подставил бы любой адрес. Обёртка применяется ДО TLS: заголовок PROXY
// идёт первым в TCP-соединении, перед рукопожатием.
func ProxyListener(trusted []netip.Prefix) (func(net.Listener) net.Listener, error) {
	if len(trusted) == 0 {
		return nil, ErrNoTrustedProxies
	}
	policy := func(opts proxyproto.ConnPolicyOptions) (proxyproto.Policy, error) {
		addr, ok := opts.Upstream.(*net.TCPAddr)
		if !ok {
			return proxyproto.REJECT, nil
		}
		ip, ok := netip.AddrFromSlice(addr.IP)
		if !ok {
			return proxyproto.REJECT, nil
		}
		ip = ip.Unmap()
		for _, p := range trusted {
			if p.Contains(ip) {
				return proxyproto.REQUIRE, nil
			}
		}
		return proxyproto.REJECT, nil
	}
	return func(l net.Listener) net.Listener {
		return &proxyproto.Listener{Listener: l, ConnPolicy: policy, ReadHeaderTimeout: proxyHeaderTimeout}
	}, nil
}
