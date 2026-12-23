package server

import (
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"golang.org/x/net/idna"
	"golang.org/x/net/publicsuffix"
)

func (s *Server) buildURL(r *http.Request, path string) string {
	if r == nil {
		return path
	}
	cfg := s.currentConfig()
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
		if !protoResolved && strings.EqualFold(firstHeaderValue(r.Header.Get("Front-End-Https")), "on") {
			proto, protoResolved = "https", true
		}
	}
	if r.TLS != nil && !protoResolved {
		proto = "https"
	}

	domains := configuredDomains(os.Getenv("DOMAIN"))
	host, hostPort := "", ""
	_, requestHostPort, requestHostValid := splitURLHost(r.Host)
	onionAddress := s.localOnionAddress()
	if onionAddress == "" {
		onionAddress = configStringAt(cfg.Values, "server", "tor", "onion_address")
	}
	i2pAddress := s.localI2PAddress()
	if i2pAddress == "" {
		i2pAddress = configStringAt(cfg.Values, "server", "i2p", "address")
	}
	i2pEnabled := configBoolAt(cfg.Values, "server", "i2p", "enabled") && i2pAddress != ""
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
		forwardedHost := false
		for _, header := range []string{"X-Forwarded-Host", "X-Real-Host", "X-Original-Host"} {
			if host == "" {
				if candidate, port, ok := splitURLHost(firstHeaderValue(r.Header.Get(header))); ok {
					host, hostPort = candidate, port
					forwardedHost = true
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
		if forwardedHost {
			observedScheme := proto
			if !protoResolved {
				observedScheme = "https"
			}
			s.observeURLHost(host, hostPort, observedScheme)
		}
	}
	if host == "" {
		if candidate, port, ok := splitURLHost(r.Host); ok && ((len(domains) > 0 && domainAllowed(candidate, domains)) || (len(domains) == 0 && s.isOwnURLHost(candidate))) {
			host, hostPort = candidate, port
		}
	}
	if host == "" && len(domains) > 0 {
		host = strings.TrimPrefix(domains[0], "*.")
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
	if host == "" && len(domains) == 1 && strings.HasPrefix(domains[0], "*.") {
		host = strings.TrimPrefix(domains[0], "*.")
	}
	if host == "" {
		return path
	}

	port := ""
	if trustedProxy {
		port = validPort(firstHeaderValue(r.Header.Get("X-Forwarded-Port")))
		if port == "" {
			port = validPort(firstHeaderValue(r.Header.Get("X-Real-Port")))
		}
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
			port = strconv.Itoa(configIntAt(cfg.Values, "server", "tor", "virtual_port"))
			if i2pEnabled && (i2pRequest || strings.EqualFold(host, i2pAddress)) {
				port = strconv.Itoa(configIntAt(cfg.Values, "server", "i2p", "virtual_port"))
			}
			if port == "0" || port == "" {
				port = "80"
			}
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

func (s *Server) isOwnURLHost(host string) bool {
	if strings.EqualFold(host, "localhost") || net.ParseIP(host) != nil && net.ParseIP(host).IsLoopback() {
		return false
	}
	if hostname, err := os.Hostname(); err == nil && strings.EqualFold(strings.TrimSuffix(hostname, "."), host) {
		return true
	}
	if candidate, _, ok := splitURLHost(os.Getenv("HOSTNAME")); ok && strings.EqualFold(candidate, host) {
		return true
	}
	for _, origin := range s.learnedURLOrigins() {
		parsed, err := url.Parse(origin)
		if err == nil {
			candidate, _, ok := splitURLHost(parsed.Host)
			if ok && strings.EqualFold(candidate, host) {
				return true
			}
		}
	}
	interfaces, err := net.Interfaces()
	if err != nil {
		return false
	}
	for _, networkInterface := range interfaces {
		addresses, err := networkInterface.Addrs()
		if err != nil {
			continue
		}
		for _, address := range addresses {
			candidate, _, err := net.ParseCIDR(address.String())
			if err == nil && !candidate.IsLoopback() && candidate.String() == host {
				return true
			}
		}
	}
	return false
}

func (s *Server) BuildURL(r *http.Request, path string) string { return s.buildURL(r, path) }

func (s *Server) BuildAbsoluteURL(r *http.Request, path string) (string, bool) {
	value := s.buildURL(r, path)
	parsed, err := url.Parse(value)
	return value, err == nil && parsed.IsAbs() && parsed.Host != ""
}

func (s *Server) BuildStartupURL(path string) (string, bool) {
	cfg := s.currentConfig()
	if cfg == nil {
		return "", false
	}
	secure := configBoolAt(cfg.Values, "server", "ssl", "enabled") || s.port == "443"
	urls := ResolveStartupURLs([]string{s.port}, []bool{secure}, cfg.Server.BaseURL)
	if len(urls) == 0 {
		return "", false
	}
	base, err := url.Parse(urls[0])
	if err != nil {
		return "", false
	}
	base.Path = strings.TrimRight(base.Path, "/") + path
	return base.String(), true
}

func (s *Server) GetURLVars(r *http.Request) (string, string, string) {
	value := s.buildURL(r, "")
	parsed, err := url.Parse(value)
	if err != nil || parsed.Host == "" {
		return "", "", ""
	}
	host, port, ok := splitURLHost(parsed.Host)
	if !ok {
		return "", "", ""
	}
	return parsed.Scheme, host, port
}

func (s *Server) requestURLOrigin(r *http.Request) string {
	value := s.buildURL(r, "")
	parsed, err := url.Parse(value)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return ""
	}
	return parsed.Scheme + "://" + parsed.Host
}

func (s *Server) observeURLHost(host, port, scheme string) {
	cfg := s.currentConfig()
	if cfg == nil || !configBoolAt(cfg.Values, "server", "url_detection", "learning") || !configBoolAt(cfg.Values, "server", "url_detection", "live_reload") {
		return
	}
	domains := configuredDomains(os.Getenv("DOMAIN"))
	if len(domains) > 1 || len(domains) == 1 && !strings.EqualFold(host, strings.TrimPrefix(domains[0], "*.")) && !strings.HasSuffix(host, "."+strings.TrimPrefix(domains[0], "*.")) {
		return
	}
	minimum := configIntAt(cfg.Values, "server", "url_detection", "min_samples")
	if minimum < 1 {
		minimum = 3
	}
	window := 5 * time.Minute
	if value := configStringAt(cfg.Values, "server", "url_detection", "sample_window"); value != "" {
		if parsed, err := time.ParseDuration(value); err == nil {
			window = parsed
		}
	}
	hostKey := host
	originHost := host
	if port != "" && port != "80" && port != "443" {
		originHost = net.JoinHostPort(host, port)
	}
	origin := scheme + "://" + originHost
	s.urlLearningMu.Lock()
	defer s.urlLearningMu.Unlock()
	if s.urlSamples == nil {
		s.urlSamples = map[string][]time.Time{}
		s.learnedOrigins = map[string]string{}
	}
	now := time.Now()
	cutoff := now.Add(-window)
	for candidate, samples := range s.urlSamples {
		kept := samples[:0]
		for _, sample := range samples {
			if !sample.Before(cutoff) {
				kept = append(kept, sample)
			}
		}
		if len(kept) == 0 {
			delete(s.urlSamples, candidate)
			delete(s.learnedOrigins, candidate)
		} else {
			s.urlSamples[candidate] = kept
		}
	}
	samples := append(s.urlSamples[hostKey], now)
	kept := samples[:0]
	for _, sample := range samples {
		if !sample.Before(cutoff) {
			kept = append(kept, sample)
		}
	}
	s.urlSamples[hostKey] = kept
	if len(kept) >= minimum {
		previous, learned := s.learnedOrigins[hostKey]
		s.learnedOrigins[hostKey] = origin
		if configBoolAt(cfg.Values, "server", "url_detection", "log_changes") && (!learned || previous != origin) {
			log.Printf("url.domain_changed host=%s scheme=%s", hostKey, scheme)
		}
	}
}

func (s *Server) learnedURLOrigins() []string {
	s.urlLearningMu.Lock()
	defer s.urlLearningMu.Unlock()
	origins := make([]string, 0, len(s.learnedOrigins))
	for _, origin := range s.learnedOrigins {
		origins = append(origins, origin)
	}
	return origins
}

func (s *Server) GetBaseDomain() string {
	domains := configuredDomains(os.Getenv("DOMAIN"))
	if len(domains) > 0 {
		base, err := publicsuffix.EffectiveTLDPlusOne(strings.TrimPrefix(domains[0], "*."))
		if err == nil {
			return base
		}
	}
	s.urlLearningMu.Lock()
	defer s.urlLearningMu.Unlock()
	counts := map[string]int{}
	for host := range s.learnedOrigins {
		base, err := publicsuffix.EffectiveTLDPlusOne(host)
		if err == nil {
			counts[base]++
		}
	}
	best, count := "", 0
	for base, value := range counts {
		if value > count {
			best, count = base, value
		}
	}
	return best
}

func (s *Server) GetWildcardDomain() string {
	domains := configuredDomains(os.Getenv("DOMAIN"))
	if len(domains) > 1 {
		base, err := publicsuffix.EffectiveTLDPlusOne(strings.TrimPrefix(domains[0], "*."))
		if err == nil {
			for _, domain := range domains[1:] {
				candidate := strings.TrimPrefix(domain, "*.")
				if candidate != base && strings.HasSuffix(candidate, "."+base) {
					return "*." + base
				}
			}
		}
		return ""
	}
	if len(domains) == 1 && strings.HasPrefix(domains[0], "*.") {
		return domains[0]
	}
	s.urlLearningMu.Lock()
	defer s.urlLearningMu.Unlock()
	byBase := map[string]map[string]bool{}
	for host := range s.learnedOrigins {
		base, err := publicsuffix.EffectiveTLDPlusOne(host)
		if err != nil {
			continue
		}
		if byBase[base] == nil {
			byBase[base] = map[string]bool{}
		}
		byBase[base][host] = true
	}
	for base, hosts := range byBase {
		if len(hosts) < 2 {
			continue
		}
		for host := range hosts {
			if host != base {
				return "*." + base
			}
		}
	}
	return ""
}

func (s *Server) baseURL(r *http.Request) string {
	prefix := normalizedBaseURL(s.currentConfig().Server.BaseURL)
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
	seen := make(map[string]bool, len(domains))
	for _, value := range domains {
		value = NormalizeDomainEntry(value)
		if value == "" {
			continue
		}
		wildcard := strings.HasPrefix(value, "*.")
		if wildcard {
			value = strings.TrimPrefix(value, "*.")
		}
		if host, _, ok := splitURLHost(value); ok {
			if wildcard {
				host = "*." + host
			}
			if seen[host] {
				continue
			}
			seen[host] = true
			validated = append(validated, host)
		}
	}
	return validated
}

func NormalizeDomainEntry(entry string) string {
	value := strings.TrimSpace(entry)
	if index := strings.Index(value, "://"); index >= 0 {
		scheme := strings.ToLower(value[:index])
		if scheme != "http" && scheme != "https" {
			return ""
		}
		value = value[index+3:]
	}
	if index := strings.IndexAny(value, "/?#"); index >= 0 {
		value = value[:index]
	}
	if strings.Contains(value, "@") {
		return ""
	}
	if host, _, err := net.SplitHostPort(value); err == nil {
		value = host
	}
	return strings.TrimSuffix(strings.ToLower(value), ".")
}

// ResolveStartupURLs builds listener URLs without request headers or guessed localhost values.
func ResolveStartupURLs(ports []string, tlsPorts []bool, baseURL string) []string {
	host := ""
	if first := NormalizeDomainEntry(strings.Split(os.Getenv("DOMAIN"), ",")[0]); first != "" {
		host = startupHost(first)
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
