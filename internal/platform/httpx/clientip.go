package httpx

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"strings"
)

// HeaderForwardedFor — заголовок цепочки адресов прокси.
const HeaderForwardedFor = "X-Forwarded-For"

type clientIPKey struct{}

// ParseTrustedProxies разбирает перечень сетей балансировщиков в записи
// CIDR (конфигурация http.trusted_proxies).
func ParseTrustedProxies(cidrs []string) ([]netip.Prefix, error) {
	out := make([]netip.Prefix, 0, len(cidrs))
	for _, c := range cidrs {
		p, err := netip.ParsePrefix(strings.TrimSpace(c))
		if err != nil {
			return nil, fmt.Errorf("доверенная сеть %q: %w", c, err)
		}
		out = append(out, p.Masked())
	}
	return out, nil
}

// ClientIP определяет адрес клиента и помещает его в контекст
// (ClientIPFromContext): по нему работают ограничение частоты и журнал
// безопасности.
//
// X-Forwarded-For читается только если запрос пришёл от доверенного
// прокси (13a-technology-stack.md, раздел 3.1): иначе любой клиент
// подставит в заголовок чужой адрес и обойдёт ограничение частоты.
// Цепочка разбирается справа налево — правые адреса дописаны нашими
// прокси, левые прислал клиент; клиентом считается первый недоверенный
// адрес. Нераспознанный элемент цепочки прекращает разбор: всё левее
// него мог подделать клиент.
func ClientIP(trusted []netip.Prefix) Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if ip, ok := clientIP(r, trusted); ok {
				r = r.WithContext(context.WithValue(r.Context(), clientIPKey{}, ip))
			}
			next.ServeHTTP(w, r)
		})
	}
}

// ClientIPFromContext возвращает адрес клиента, определённый ClientIP.
func ClientIPFromContext(ctx context.Context) (netip.Addr, bool) {
	ip, ok := ctx.Value(clientIPKey{}).(netip.Addr)
	return ip, ok
}

func clientIP(r *http.Request, trusted []netip.Prefix) (netip.Addr, bool) {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	candidate, err := netip.ParseAddr(host)
	if err != nil {
		return netip.Addr{}, false
	}
	candidate = candidate.Unmap()

	var hops []string
	for _, v := range r.Header.Values(HeaderForwardedFor) {
		hops = append(hops, strings.Split(v, ",")...)
	}
	for i := len(hops) - 1; i >= 0 && isTrusted(candidate, trusted); i-- {
		next, err := netip.ParseAddr(strings.TrimSpace(hops[i]))
		if err != nil {
			break
		}
		candidate = next.Unmap()
	}
	return candidate, true
}

func isTrusted(ip netip.Addr, trusted []netip.Prefix) bool {
	for _, p := range trusted {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}
