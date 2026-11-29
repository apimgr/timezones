package overlay

import (
	"crypto/rand"
	"fmt"
	"math/big"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// TorConfig contains the server.tor settings used by the managed Tor process.
type TorConfig struct {
	Binary                    string
	Expose                    bool
	ContactEmail              string
	UseNetwork                bool
	MaxCircuits               int
	StartupTimeout            int
	CircuitTimeout            int
	BootstrapTimeout          int
	SafeLogging               bool
	MaxStreamsPerCircuit      int
	CloseCircuitOnStreamLimit bool
	BandwidthRate             string
	BandwidthBurst            string
	MaxMonthlyBandwidth       string
	NumIntroPoints            int
	VirtualPort               int
}

// I2PConfig contains the server.i2p settings used by the managed eepsite.
type I2PConfig struct {
	Enabled          bool
	Expose           bool
	Binary           string
	SAMAddress       string
	VirtualPort      int
	InboundLength    int
	OutboundLength   int
	InboundQuantity  int
	OutboundQuantity int
	SignatureType    int
	BootstrapTimeout int
}

// DefaultTorConfig returns AI.md's Tor defaults. Tor has no enable toggle;
// provider discovery decides whether the hidden service starts.
func DefaultTorConfig() TorConfig {
	return TorConfig{
		MaxCircuits:               32,
		StartupTimeout:            60,
		CircuitTimeout:            60,
		BootstrapTimeout:          180,
		SafeLogging:               true,
		MaxStreamsPerCircuit:      100,
		CloseCircuitOnStreamLimit: true,
		BandwidthRate:             "1 MB",
		BandwidthBurst:            "2 MB",
		MaxMonthlyBandwidth:       "100 GB",
		NumIntroPoints:            3,
		VirtualPort:               80,
	}
}

// DefaultI2PConfig returns the base I2P defaults. Enabled is computed by the
// caller from container status unless the operator supplied a value.
func DefaultI2PConfig() I2PConfig {
	return I2PConfig{
		SAMAddress:       "127.0.0.1:7656",
		VirtualPort:      80,
		InboundLength:    3,
		OutboundLength:   3,
		InboundQuantity:  5,
		OutboundQuantity: 5,
		SignatureType:    7,
		BootstrapTimeout: 300,
	}
}

var (
	torBandwidthPattern = regexp.MustCompile(`^[0-9]+[[:space:]]+(?:bytes?|KB|MB|GB|TB)$`)
	torMonthlyPattern   = regexp.MustCompile(`^(?:unlimited|[0-9]+[[:space:]]+(?:bytes?|KB|MB|GB|TB))$`)
)

// ValidateTorConfig rejects values that cannot safely be rendered into torrc.
func ValidateTorConfig(cfg TorConfig) error {
	if cfg.MaxCircuits < 1 || cfg.MaxCircuits > 128 {
		return fmt.Errorf("server.tor.max_circuits must be in 1..128")
	}
	if cfg.StartupTimeout < 10 || cfg.StartupTimeout > 300 {
		return fmt.Errorf("server.tor.startup_timeout must be in 10..300")
	}
	if cfg.CircuitTimeout < 10 || cfg.CircuitTimeout > 300 {
		return fmt.Errorf("server.tor.circuit_timeout must be in 10..300")
	}
	if cfg.BootstrapTimeout < 30 || cfg.BootstrapTimeout > 600 {
		return fmt.Errorf("server.tor.bootstrap_timeout must be in 30..600")
	}
	if cfg.MaxStreamsPerCircuit < 10 || cfg.MaxStreamsPerCircuit > 500 {
		return fmt.Errorf("server.tor.max_streams_per_circuit must be in 10..500")
	}
	if cfg.NumIntroPoints < 3 || cfg.NumIntroPoints > 10 {
		return fmt.Errorf("server.tor.num_intro_points must be in 3..10")
	}
	if cfg.VirtualPort < 1 || cfg.VirtualPort > 65535 {
		return fmt.Errorf("server.tor.virtual_port must be in 1..65535")
	}
	if !torBandwidthPattern.MatchString(cfg.BandwidthRate) || !torBandwidthPattern.MatchString(cfg.BandwidthBurst) {
		return fmt.Errorf("server.tor bandwidth rate and burst must be a Tor bandwidth value")
	}
	if !torMonthlyPattern.MatchString(cfg.MaxMonthlyBandwidth) {
		return fmt.Errorf("server.tor.max_monthly_bandwidth must be a Tor bandwidth value or unlimited")
	}
	return nil
}

// ValidateI2PConfig rejects values outside the documented SAM/router bounds.
func ValidateI2PConfig(cfg I2PConfig) error {
	if cfg.SAMAddress == "" {
		cfg.SAMAddress = "127.0.0.1:7656"
	}
	if _, _, err := net.SplitHostPort(cfg.SAMAddress); err != nil {
		return fmt.Errorf("server.i2p.sam_address must be host:port")
	}
	if cfg.VirtualPort < 1 || cfg.VirtualPort > 65535 {
		return fmt.Errorf("server.i2p.virtual_port must be in 1..65535")
	}
	if cfg.InboundLength < 0 || cfg.InboundLength > 7 || cfg.OutboundLength < 0 || cfg.OutboundLength > 7 {
		return fmt.Errorf("server.i2p tunnel lengths must be in 0..7")
	}
	if cfg.InboundQuantity < 1 || cfg.InboundQuantity > 16 || cfg.OutboundQuantity < 1 || cfg.OutboundQuantity > 16 {
		return fmt.Errorf("server.i2p tunnel quantities must be in 1..16")
	}
	if cfg.BootstrapTimeout < 30 || cfg.BootstrapTimeout > 600 {
		return fmt.Errorf("server.i2p.bootstrap_timeout must be in 30..600")
	}
	if cfg.SignatureType < 0 || cfg.SignatureType > 255 {
		return fmt.Errorf("server.i2p.signature_type must be in 0..255")
	}
	return nil
}

func ensurePrivateDir(path string) error {
	if path == "" {
		return fmt.Errorf("overlay directory path is empty")
	}
	if err := os.MkdirAll(path, 0700); err != nil {
		return err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("overlay path is not a real directory: %s", path)
	}
	return os.Chmod(path, 0700)
}

func ensurePrivateFile(path string, data []byte) error {
	if err := ensurePrivateDir(filepath.Dir(path)); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".overlay-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if err := tmp.Chmod(0600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return err
	}
	return syncDirectory(filepath.Dir(path))
}

func ensurePrivateLog(path string) error {
	if err := ensurePrivateDir(filepath.Dir(path)); err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	if err := file.Chmod(0600); err != nil {
		_ = file.Close()
		return err
	}
	return file.Close()
}

func allocateLoopbackListener() (net.Listener, error) {
	for attempt := 0; attempt < 1000; attempt++ {
		port, err := randomOverlayPort()
		if err != nil {
			return nil, err
		}
		listener, err := net.Listen("tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
		if err == nil {
			return listener, nil
		}
	}
	return nil, fmt.Errorf("unable to reserve a loopback port in 64000..64999")
}

func randomOverlayPort() (int, error) {
	value, err := rand.Int(rand.Reader, big.NewInt(1000))
	if err != nil {
		return 0, err
	}
	return 64000 + int(value.Int64()), nil
}

func syncDirectory(path string) error {
	directory, err := os.Open(path)
	if err != nil {
		return err
	}
	defer directory.Close()
	return directory.Sync()
}

func resolveBinary(configured string, paths []string, name string) (string, error) {
	if configured != "" {
		info, err := os.Stat(configured)
		if err != nil || info.IsDir() {
			return "", fmt.Errorf("configured %s binary not found: %s", name, configured)
		}
		return configured, nil
	}
	for _, candidate := range paths {
		info, err := os.Stat(candidate)
		if err == nil && !info.IsDir() {
			return candidate, nil
		}
	}
	return exec.LookPath(name)
}

func sanitizeSAMAddress(value string) string {
	if strings.TrimSpace(value) == "" {
		return "127.0.0.1:7656"
	}
	return strings.TrimSpace(value)
}
