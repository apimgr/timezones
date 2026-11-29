package server

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"strings"
)

var proxyHeaders = []string{"X-Forwarded-For", "Forwarded", "CF-Connecting-IP", "True-Client-IP", "X-Real-IP", "X-Client-IP"}

func (s *Server) realIPMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		peer, valid := normalizeProxyAddress(r.RemoteAddr)
		if !valid || !s.isTrustedProxy(peer) {
			next.ServeHTTP(w, r)
			return
		}
		r = r.WithContext(context.WithValue(r.Context(), trustedProxyContextKey{}, true))
		if client := s.clientIPFromHeaders(r, peer); client.IsValid() {
			r.RemoteAddr = client.String()
		} else {
			r.RemoteAddr = peer.String()
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) isTrustedProxy(address netip.Addr) bool {
	if alwaysTrustedProxy(address) {
		return true
	}
	values, _ := configValueAt(s.currentConfig().Values, "server", "trusted_proxies", "additional").([]any)
	for index, value := range values {
		text, ok := value.(string)
		if !ok {
			s.warnGeoIP(fmt.Sprintf("trusted_proxy:%d", index), "server.trusted_proxies.additional entry %d is invalid", index)
			continue
		}
		prefix, err := parseProxyPrefix(text)
		if err != nil {
			s.warnGeoIP("trusted_proxy:"+strings.TrimSpace(text), "server.trusted_proxies.additional entry %d is invalid", index)
			continue
		}
		if prefix.Contains(address) {
			return true
		}
	}
	return false
}

func (s *Server) clientIPFromHeaders(r *http.Request, peer netip.Addr) netip.Addr {
	selection := strings.TrimSpace(configStringAt(s.currentConfig().Values, "server", "trusted_proxies", "client_ip_header"))
	if selection == "" {
		selection = "auto"
	}
	var header string
	var values []string
	if strings.EqualFold(selection, "auto") {
		for _, candidate := range proxyHeaders {
			if current := r.Header.Values(candidate); len(current) > 0 {
				header, values = candidate, current
				break
			}
		}
	} else {
		header = http.CanonicalHeaderKey(selection)
		values = r.Header.Values(header)
	}
	if len(values) == 0 {
		return peer
	}
	hops := make([]string, 0, 8)
	switch strings.ToLower(header) {
	case "x-forwarded-for":
		for _, value := range values {
			hops = append(hops, strings.Split(value, ",")...)
		}
	case "forwarded":
		for _, value := range values {
			for _, element := range splitForwarded(value, ',') {
				for _, parameter := range splitForwarded(element, ';') {
					name, value, found := strings.Cut(strings.TrimSpace(parameter), "=")
					if found && strings.EqualFold(strings.TrimSpace(name), "for") {
						hops = append(hops, strings.Trim(strings.TrimSpace(value), `"`))
						break
					}
				}
			}
		}
	default:
		if len(values) > 0 {
			hops = []string{values[0]}
		}
	}
	if len(hops) > 32 {
		hops = hops[len(hops)-32:]
	}
	client := peer
	for index := len(hops) - 1; index >= 0; index-- {
		hop, valid := normalizeProxyAddress(hops[index])
		if !valid {
			return client
		}
		client = hop
		if !s.isTrustedProxy(hop) {
			return hop
		}
	}
	return client
}

func normalizeProxyAddress(value string) (netip.Addr, bool) {
	value = strings.TrimSpace(value)
	if value == "" || strings.EqualFold(value, "unknown") || strings.HasPrefix(value, "_") {
		return netip.Addr{}, false
	}
	if host, _, err := net.SplitHostPort(value); err == nil {
		value = host
	} else {
		value = strings.Trim(value, "[]")
	}
	address, err := netip.ParseAddr(value)
	if err != nil {
		return netip.Addr{}, false
	}
	return address.WithZone("").Unmap(), true
}

func parseProxyPrefix(value string) (netip.Prefix, error) {
	value = strings.TrimSpace(value)
	if address, ok := normalizeProxyAddress(value); ok {
		return netip.PrefixFrom(address, address.BitLen()), nil
	}
	prefix, err := netip.ParsePrefix(value)
	if err != nil {
		return netip.Prefix{}, err
	}
	address := prefix.Addr().WithZone("")
	bits := prefix.Bits()
	if address.Is4In6() {
		if bits < 96 {
			return netip.Prefix{}, fmt.Errorf("IPv4-mapped prefix %q is broader than IPv4", value)
		}
		address, bits = address.Unmap(), bits-96
	}
	return netip.PrefixFrom(address, bits).Masked(), nil
}

func alwaysTrustedProxy(address netip.Addr) bool {
	return address.IsValid() && (address.IsLoopback() || address.IsPrivate() || address.IsLinkLocalUnicast() || address.IsUnspecified())
}

func splitForwarded(value string, separator rune) []string {
	parts := make([]string, 0, 4)
	start, quoted, escaped := 0, false, false
	for index, char := range value {
		if escaped {
			escaped = false
			continue
		}
		if char == '\\' && quoted {
			escaped = true
			continue
		}
		if char == '"' {
			quoted = !quoted
			continue
		}
		if char == separator && !quoted {
			parts = append(parts, value[start:index])
			start = index + 1
		}
	}
	return append(parts, value[start:])
}
