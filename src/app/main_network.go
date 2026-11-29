package app

import (
	"crypto/rand"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/apimgr/timezones/src/ssl"
	"gopkg.in/yaml.v3"
)

func isApplicationContainer() bool {
	if os.Getenv("INVOCATION_ID") != "" || os.Getenv("RC_SVCNAME") != "" {
		return false
	}
	if _, err := os.Stat("/.dockerenv"); err == nil {
		return true
	}
	if _, err := os.Stat("/run/.containerenv"); err == nil {
		return true
	}
	if os.Getenv("KUBERNETES_SERVICE_HOST") != "" {
		return true
	}
	if container := strings.ToLower(strings.TrimSpace(os.Getenv("container"))); container != "" {
		return container != "lxc" && container != "systemd-nspawn"
	}
	if contents, err := os.ReadFile(filepath.Clean("/proc/1/cgroup")); err == nil {
		for _, marker := range []string{"docker", "kubepods", "containerd"} {
			if strings.Contains(strings.ToLower(string(contents)), marker) {
				return true
			}
		}
	}
	return false
}

func parseListenerPorts(value string) ([]string, error) {
	parts := strings.Split(strings.TrimSpace(value), ",")
	if len(parts) < 1 || len(parts) > 2 || strings.TrimSpace(value) == "" {
		return nil, fmt.Errorf("expected one port or HTTP,HTTPS ports")
	}
	ports := make([]string, 0, len(parts))
	seen := map[string]bool{}
	for _, part := range parts {
		port, err := strconv.Atoi(strings.TrimSpace(part))
		if err != nil || port < 1 || port > 65535 {
			return nil, fmt.Errorf("port %q must be between 1 and 65535", strings.TrimSpace(part))
		}
		canonical := strconv.Itoa(port)
		if seen[canonical] {
			return nil, fmt.Errorf("port %s is configured more than once", canonical)
		}
		seen[canonical] = true
		ports = append(ports, canonical)
	}
	return ports, nil
}

func normalizeListenAddress(address string) string {
	address = strings.TrimSpace(address)
	if strings.HasPrefix(address, "[") && strings.HasSuffix(address, "]") {
		return strings.TrimSuffix(strings.TrimPrefix(address, "["), "]")
	}
	return address
}

func sslConfigFromValues(values map[string]any, configDir string) ssl.Config {
	settings := mapValue(values, "server", "ssl")
	le := mapValue(settings, "letsencrypt")
	fqdn := strings.TrimSpace(stringValue(values, "server", "fqdn"))
	if fqdn == "" {
		fqdn = strings.TrimSpace(os.Getenv("DOMAIN"))
	}
	if comma := strings.IndexByte(fqdn, ','); comma >= 0 {
		fqdn = strings.TrimSpace(fqdn[:comma])
	}
	certPath, _ := settings["cert"].(string)
	keyPath, _ := settings["key"].(string)
	if certPath != "" && !filepath.IsAbs(certPath) {
		certPath = filepath.Join(configDir, certPath)
	}
	if keyPath != "" && !filepath.IsAbs(keyPath) {
		keyPath = filepath.Join(configDir, keyPath)
	}
	challenge, _ := le["challenge"].(string)
	return ssl.Config{
		Enabled: boolValue(settings["enabled"]), CertFile: certPath, KeyFile: keyPath,
		ConfigDir: configDir, CertPath: filepath.Join(configDir, "ssl"), FQDN: fqdn,
		MinVersion:  stringFromMap(settings, "min_version"),
		LetsEncrypt: ssl.LetsEncryptConfig{Enabled: boolValue(le["enabled"]), Email: stringFromMap(le, "email"), Challenge: ssl.ParseChallenge(challenge), DNSProviderType: stringFromMap(le, "dns_provider")},
	}
}

func configuredDomains(primary string) []string {
	seen := make(map[string]bool)
	domains := make([]string, 0)
	for _, candidate := range append([]string{primary}, strings.Split(os.Getenv("DOMAIN"), ",")...) {
		candidate = strings.TrimSpace(candidate)
		if candidate != "" && !seen[candidate] {
			seen[candidate] = true
			domains = append(domains, candidate)
		}
	}
	return domains
}

func mapValue(parent map[string]any, keys ...string) map[string]any {
	current := parent
	for _, key := range keys {
		next, ok := current[key].(map[string]any)
		if !ok {
			return map[string]any{}
		}
		current = next
	}
	return current
}

func stringValue(parent map[string]any, keys ...string) string {
	if len(keys) == 0 {
		return ""
	}
	current := parent
	for _, key := range keys[:len(keys)-1] {
		current = mapValue(current, key)
	}
	value, _ := current[keys[len(keys)-1]].(string)
	return value
}

func stringFromMap(values map[string]any, key string) string {
	value, _ := values[key].(string)
	return value
}

func boolValue(value any) bool { result, _ := value.(bool); return result }

func randomUnusedPort() (string, error) {
	for attempt := 0; attempt < 1000; attempt++ {
		selected, err := rand.Int(rand.Reader, big.NewInt(1000))
		if err != nil {
			return "", err
		}
		port := 64000 + int(selected.Int64())
		listener, err := net.Listen("tcp", net.JoinHostPort("::", strconv.Itoa(port)))
		if err != nil {
			listener, err = net.Listen("tcp", net.JoinHostPort("0.0.0.0", strconv.Itoa(port)))
		}
		if err != nil {
			continue
		}
		if closeErr := listener.Close(); closeErr != nil {
			return "", fmt.Errorf("release selected port %d: %w", port, closeErr)
		}
		return strconv.Itoa(port), nil
	}
	return "", fmt.Errorf("no unused port found in 64000-64999")
}

func readServerListenerConfig(configDir string) (string, string) {
	content, err := os.ReadFile(filepath.Join(configDir, "server.yml"))
	if err != nil {
		return "", ""
	}
	var values struct {
		Server struct {
			Port    string `yaml:"port"`
			Address string `yaml:"address"`
		} `yaml:"server"`
	}
	if err := yaml.Unmarshal(content, &values); err != nil {
		return "", ""
	}
	return strings.TrimSpace(values.Server.Port), strings.TrimSpace(values.Server.Address)
}
