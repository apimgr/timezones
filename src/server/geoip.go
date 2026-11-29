package server

import (
	"fmt"
	"log"
	"net"
	"net/http"
	"strings"

	"github.com/apimgr/timezones/src/geoip"
)

func (s *Server) geoIPMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.geoIP == nil {
			next.ServeHTTP(w, r)
			return
		}
		ip := requestIP(r.RemoteAddr)
		if ip == nil || allowlistedIP(ip, s.currentConfig().Values, func(message string, args ...any) {
			s.warnGeoIP("allowlist:"+fmt.Sprintf(message, args...), message, args...)
		}) {
			next.ServeHTTP(w, r)
			return
		}
		enabled := geoIPEnabled(s.currentConfig().Values)
		geoConfig, _ := configValueAt(s.currentConfig().Values, "server", "geoip").(map[string]any)
		policy, err := geoip.NewPolicy(enabled, stringList(geoConfig["deny_countries"]), stringList(geoConfig["allow_countries"]))
		if err != nil {
			s.warnGeoIP("policy", "invalid GeoIP country policy: %v", err)
			next.ServeHTTP(w, r)
			return
		}
		blocked, location, err := s.geoIP.Evaluate(ip, policy, false)
		if err != nil {
			s.warnGeoIP("lookup", "GeoIP lookup failed; continuing without country blocking: %v", err)
		}
		if !blocked {
			next.ServeHTTP(w, r)
			return
		}
		log.Printf("WARN GeoIP blocked request ip=%s country=%s path=%s", ip, location.CountryCode, r.URL.Path)
		respondError(w, http.StatusForbidden, "Request blocked by country policy")
	})
}

func geoIPEnabled(values map[string]any) bool {
	geoConfig, _ := configValueAt(values, "server", "geoip").(map[string]any)
	enabled, exists := geoConfig["enabled"].(bool)
	return !exists || enabled
}

func (s *Server) warnGeoIP(key, message string, args ...any) {
	if _, loaded := s.geoIPWarnings.LoadOrStore(key, struct{}{}); !loaded {
		log.Printf(message, args...)
	}
}

func stringList(value any) []string {
	switch values := value.(type) {
	case []string:
		return append([]string(nil), values...)
	case []any:
		result := make([]string, 0, len(values))
		for _, item := range values {
			if text, ok := item.(string); ok {
				result = append(result, text)
			}
		}
		return result
	default:
		return nil
	}
}

func requestIP(address string) net.IP {
	host := address
	if parsed, _, err := net.SplitHostPort(address); err == nil {
		host = parsed
	}
	return net.ParseIP(strings.Trim(host, "[]"))
}

func allowlistedIP(ip net.IP, values map[string]any, warn func(string, ...any)) bool {
	entries, _ := configValueAt(values, "server", "security", "allowlist").([]any)
	for index, entry := range entries {
		mapping, ok := entry.(map[string]any)
		if !ok {
			warn("server.security.allowlist entry %d field cidr is invalid", index)
			continue
		}
		cidr, _ := mapping["cidr"].(string)
		cidr = strings.TrimSpace(cidr)
		network, err := parseSecurityCIDR(cidr)
		if err != nil {
			warn("server.security.allowlist entry %d field cidr is invalid", index)
			continue
		}
		if network.Contains(ip) {
			return true
		}
	}
	return false
}

func parseSecurityCIDR(value string) (*net.IPNet, error) {
	value = strings.TrimSpace(value)
	if address := net.ParseIP(value); address != nil {
		if ipv4 := address.To4(); ipv4 != nil {
			return &net.IPNet{IP: ipv4, Mask: net.CIDRMask(32, 32)}, nil
		}
		return &net.IPNet{IP: address, Mask: net.CIDRMask(128, 128)}, nil
	}
	address, network, err := net.ParseCIDR(value)
	if err != nil {
		return nil, err
	}
	_, bits := network.Mask.Size()
	if address.To4() != nil {
		if bits < 8 {
			return nil, fmt.Errorf("IPv4 prefix /%d is too broad", bits)
		}
		network.IP = address.To4()
		network.Mask = net.CIDRMask(bits, 32)
	} else {
		if bits < 16 {
			return nil, fmt.Errorf("IPv6 prefix /%d is too broad or invalid", bits)
		}
		network.IP = address
	}
	return network, nil
}

func (s *Server) permanentlyBlockedIP(ip net.IP) (string, bool) {
	if ip == nil {
		return "", false
	}
	entries, _ := configValueAt(s.currentConfig().Values, "server", "security", "blocked_ips").([]any)
	for index, entry := range entries {
		mapping, ok := entry.(map[string]any)
		if !ok {
			s.warnGeoIP(fmt.Sprintf("blocked_ip:%d", index), "server.security.blocked_ips entry %d field cidr is invalid", index)
			continue
		}
		cidr, _ := mapping["cidr"].(string)
		network, err := parseSecurityCIDR(cidr)
		if err != nil {
			s.warnGeoIP(fmt.Sprintf("blocked_ip:%d", index), "server.security.blocked_ips entry %d field cidr is invalid", index)
			continue
		}
		if network.Contains(ip) {
			description, _ := mapping["description"].(string)
			return strings.TrimSpace(description), true
		}
	}
	return "", false
}
