package server

import (
	"net"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"

	"golang.org/x/net/idna"
)

func (s *Server) buildURL(r *http.Request, path string) string {
	proto := "http"
	protoResolved := false
	trustedProxy, _ := r.Context().Value(trustedProxyContextKey{}).(bool)
	if trustedProxy {
		switch forwarded := strings.ToLower(firstHeaderValue(r.Header.Get("X-Forwarded-Proto"))); forwarded {
		case "http", "https":
			proto = forwarded
			protoResolved = true
		}
		if !protoResolved && strings.EqualFold(firstHeaderValue(r.Header.Get("X-Forwarded-Ssl")), "on") {
			proto = "https"
			protoResolved = true
		}
		if !protoResolved {
			scheme := strings.ToLower(firstHeaderValue(r.Header.Get("X-Url-Scheme")))
			if scheme == "http" || scheme == "https" {
				proto = scheme
				protoResolved = true
			}
		}
	}
	if r.TLS != nil && !protoResolved {
		proto = "https"
	}

	domains := configuredDomains(os.Getenv("DOMAIN"))
	host, hostPort := "", ""
	_, requestHostPort, requestHostValid := splitURLHost(r.Host)
	onionAddress := s.localOnionAddress()
	i2pAddress := s.localI2PAddress()
	i2pEnabled := configBoolAt(s.config.Values, "server", "i2p", "enabled") && i2pAddress != ""
	torRequest := strings.HasPrefix(r.RemoteAddr, "tor:")
	i2pRequest := strings.HasPrefix(r.RemoteAddr, "i2p:")
	overlayHTTP := false
	if candidate, port, ok := splitURLHost(r.Host); ok && onionAddress != "" && (strings.EqualFold(candidate, onionAddress) || torRequest) {
		host, hostPort = onionAddress, port
		proto = "http"
		protoResolved = true
		overlayHTTP = true
	}
	if i2pEnabled && i2pRequest {
		host, hostPort = i2pAddress, ""
		proto, protoResolved = "http", true
		overlayHTTP = true
	} else if candidate, port, ok := splitURLHost(r.Host); ok && i2pEnabled && strings.EqualFold(candidate, i2pAddress) {
		host, hostPort = i2pAddress, port
		proto, protoResolved = "http", true
		overlayHTTP = true
	}
	if trustedProxy {
		for _, header := range []string{"X-Forwarded-Host", "X-Real-Host", "X-Original-Host"} {
			if host == "" {
				if candidate, port, ok := splitURLHost(firstHeaderValue(r.Header.Get(header))); ok {
					host, hostPort = candidate, port
					if onionAddress != "" && strings.EqualFold(candidate, onionAddress) {
						proto, protoResolved = "http", true
						overlayHTTP = true
					}
					if i2pEnabled && strings.EqualFold(candidate, i2pAddress) {
						host, hostPort = i2pAddress, port
						proto, protoResolved = "http", true
						overlayHTTP = true
					}
					break
				}
			}
		}
	}
	if host == "" {
		if candidate, port, ok := splitURLHost(r.Host); ok && (len(domains) == 0 || domainAllowed(candidate, domains)) {
			host, hostPort = candidate, port
		}
	}
	if host == "" && len(domains) > 0 {
		host = domains[0]
	}
	if host == "" {
		if hostname, err := os.Hostname(); err == nil {
			if candidate, _, ok := splitURLHost(hostname); ok {
				host = candidate
			}
		}
	}
	if host == "" {
		if candidate, _, ok := splitURLHost(os.Getenv("HOSTNAME")); ok {
			host = candidate
		}
	}
	if host == "" {
		host = firstPublicIP(true)
	}
	if host == "" {
		host = firstPublicIP(false)
	}
	if host == "" {
		host = "localhost"
	}

	port := ""
	if trustedProxy {
		port = validPort(firstHeaderValue(r.Header.Get("X-Forwarded-Port")))
	}
	if port == "" {
		port = hostPort
	}
	if port == "" && requestHostValid {
		port = requestHostPort
	}
	if port == "" {
		port = validPort(s.port)
	}
	if overlayHTTP {
		port = hostPort
		if port == "" {
			port = strconv.Itoa(configIntAt(s.config.Values, "server", "tor", "virtual_port"))
			if i2pEnabled && (i2pRequest || strings.EqualFold(host, i2pAddress)) {
				port = strconv.Itoa(configIntAt(s.config.Values, "server", "i2p", "virtual_port"))
			}
			if port == "0" || port == "" {
				port = "80"
			}
		}
	}
	if port == "" {
		if proto == "https" {
			port = "443"
		} else {
			port = "80"
		}
	}
	if (proto == "http" && port == "80") || (proto == "https" && port == "443") {
		port = ""
	}
	prefix := s.baseURL(r)
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	if prefix != "" {
		path = prefix + path
	}
	if port != "" {
		host = net.JoinHostPort(host, port)
	} else if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	return (&url.URL{Scheme: proto, Host: host, Path: path}).String()
}

func (s *Server) baseURL(r *http.Request) string {
	prefix := normalizedBaseURL(s.config.Server.BaseURL)
	trustedProxy, _ := r.Context().Value(trustedProxyContextKey{}).(bool)
	if trustedProxy {
		for _, header := range []string{"X-Forwarded-Prefix", "X-Forwarded-Path", "X-Script-Name"} {
			if candidate := normalizedBaseURL(firstHeaderValue(r.Header.Get(header))); candidate != "" {
				return candidate
			}
		}
	}
	return prefix
}

func normalizedBaseURL(value string) string {
	value = strings.TrimSpace(value)
	if value == "" || value == "/" {
		return ""
	}
	if !strings.HasPrefix(value, "/") || strings.HasPrefix(value, "//") || strings.Contains(value, "//") || strings.ContainsAny(value, "?#\\\x00\r\n") {
		return ""
	}
	for _, char := range value {
		if char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z' || char >= '0' && char <= '9' || strings.ContainsRune("/-._~", char) {
			continue
		}
		return ""
	}
	for _, segment := range strings.Split(value, "/") {
		if segment == ".." || segment == "." {
			return ""
		}
	}
	return "/" + strings.Trim(value, "/")
}

func configuredDomains(configured string) []string {
	domains := strings.Split(strings.TrimSpace(os.Getenv("DOMAIN")), ",")
	if len(domains) == 1 && strings.TrimSpace(domains[0]) == "" {
		domains = strings.Split(configured, ",")
	}
	validated := make([]string, 0, len(domains))
	for _, value := range domains {
		value = strings.TrimSpace(value)
		wildcard := strings.HasPrefix(value, "*.")
		if wildcard {
			value = strings.TrimPrefix(value, "*.")
		}
		if host, _, ok := splitURLHost(value); ok {
			if wildcard {
				host = "*." + host
			}
			validated = append(validated, host)
		}
	}
	return validated
}

// ResolveStartupURLs builds listener URLs without request headers or guessed localhost values.
func ResolveStartupURLs(ports []string, tlsPorts []bool, baseURL string) []string {
	host := ""
	if first := strings.Split(os.Getenv("DOMAIN"), ",")[0]; strings.TrimSpace(first) != "" {
		host = startupHost(strings.TrimSpace(first))
	}
	if host == "" {
		if hostname, err := os.Hostname(); err == nil {
			host = startupHost(hostname)
		}
	}
	if host == "" {
		host = startupHost(os.Getenv("HOSTNAME"))
	}
	if host == "" {
		host = firstPublicIP(true)
	}
	if host == "" {
		host = firstPublicIP(false)
	}
	if host == "" {
		return nil
	}

	base := normalizedBaseURL(baseURL)
	urls := make([]string, 0, len(ports))
	for index, port := range ports {
		secure := index < len(tlsPorts) && tlsPorts[index]
		scheme := "http"
		defaultPort := "80"
		if secure {
			scheme, defaultPort = "https", "443"
		}
		address := host
		if port != defaultPort && port != "" {
			address = net.JoinHostPort(host, port)
		} else if net.ParseIP(host) != nil && strings.Contains(host, ":") {
			address = "[" + host + "]"
		}
		urls = append(urls, (&url.URL{Scheme: scheme, Host: address, Path: base}).String())
	}
	return urls
}

func startupHost(value string) string {
	host, _, ok := splitURLHost(value)
	if !ok || strings.EqualFold(host, "localhost") || strings.HasSuffix(strings.ToLower(host), ".localhost") {
		return ""
	}
	if address := net.ParseIP(host); address != nil && address.IsLoopback() {
		return ""
	}
	return host
}

func firstPublicIP(ipv6 bool) string {
	interfaces, err := net.Interfaces()
	if err != nil {
		return ""
	}
	addresses := make([]net.IP, 0)
	for _, networkInterface := range interfaces {
		interfaceAddresses, err := networkInterface.Addrs()
		if err != nil {
			continue
		}
		for _, address := range interfaceAddresses {
			var ip net.IP
			switch value := address.(type) {
			case *net.IPNet:
				ip = value.IP
			case *net.IPAddr:
				ip = value.IP
			}
			if ip == nil || !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() || (ip.To4() == nil) != ipv6 {
				continue
			}
			addresses = append(addresses, ip)
		}
	}
	sort.Slice(addresses, func(i, j int) bool { return addresses[i].String() < addresses[j].String() })
	if len(addresses) == 0 {
		return ""
	}
	return addresses[0].String()
}

func domainAllowed(host string, domains []string) bool {
	for _, domain := range domains {
		if strings.EqualFold(host, domain) || strings.HasPrefix(domain, "*.") && strings.HasSuffix(strings.ToLower(host), strings.ToLower(domain[1:])) {
			return true
		}
	}
	return false
}

func splitURLHost(value string) (string, string, bool) {
	value = strings.TrimSpace(value)
	if value == "" || strings.ContainsAny(value, "/?#@ \t\r\n") {
		return "", "", false
	}
	host := value
	port := ""
	if parsedHost, parsedPort, err := net.SplitHostPort(value); err == nil {
		host, port = parsedHost, validPort(parsedPort)
		if port == "" {
			return "", "", false
		}
	} else if strings.HasPrefix(value, "[") && strings.HasSuffix(value, "]") {
		host = strings.TrimSuffix(strings.TrimPrefix(value, "["), "]")
	}
	if ip := net.ParseIP(host); ip != nil {
		return ip.String(), port, true
	}
	asciiHost, err := idna.Lookup.ToASCII(strings.TrimSuffix(strings.ToLower(host), "."))
	if err != nil || len(asciiHost) == 0 || len(asciiHost) > 253 {
		return "", "", false
	}
	for _, label := range strings.Split(asciiHost, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return "", "", false
		}
		for _, char := range label {
			if char >= 'a' && char <= 'z' || char >= '0' && char <= '9' || char == '-' {
				continue
			}
			return "", "", false
		}
	}
	return asciiHost, port, true
}

func validPort(value string) string {
	port, err := strconv.Atoi(value)
	if err != nil || port < 1 || port > 65535 {
		return ""
	}
	return strconv.Itoa(port)
}

func firstHeaderValue(value string) string {
	if comma := strings.IndexByte(value, ','); comma >= 0 {
		value = value[:comma]
	}
	return strings.TrimSpace(value)
}
