package overlay

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestDefaultConfigs(t *testing.T) {
	tor := DefaultTorConfig()
	if tor.MaxCircuits != 32 || tor.StartupTimeout != 60 || tor.CircuitTimeout != 60 || tor.BootstrapTimeout != 180 || !tor.SafeLogging || tor.MaxStreamsPerCircuit != 100 || !tor.CloseCircuitOnStreamLimit || tor.BandwidthRate != "1 MB" || tor.BandwidthBurst != "2 MB" || tor.MaxMonthlyBandwidth != "100 GB" || tor.NumIntroPoints != 3 || tor.VirtualPort != 80 {
		t.Fatalf("unexpected Tor defaults: %+v", tor)
	}
	i2p := DefaultI2PConfig()
	if i2p.Enabled || i2p.SAMAddress != "127.0.0.1:7656" || i2p.VirtualPort != 80 || i2p.InboundLength != 3 || i2p.OutboundLength != 3 || i2p.InboundQuantity != 5 || i2p.OutboundQuantity != 5 || i2p.SignatureType != 7 || i2p.BootstrapTimeout != 300 {
		t.Fatalf("unexpected I2P defaults: %+v", i2p)
	}
}

func TestValidateDefaults(t *testing.T) {
	if err := ValidateTorConfig(DefaultTorConfig()); err != nil {
		t.Fatal(err)
	}
	if err := ValidateI2PConfig(DefaultI2PConfig()); err != nil {
		t.Fatal(err)
	}
}

func TestValidateTorConfigRejectsEveryOutOfRangeField(t *testing.T) {
	base := DefaultTorConfig()
	tests := []struct {
		name   string
		update func(*TorConfig)
	}{
		{"circuits", func(c *TorConfig) { c.MaxCircuits = 0 }},
		{"startup timeout", func(c *TorConfig) { c.StartupTimeout = 301 }},
		{"circuit timeout", func(c *TorConfig) { c.CircuitTimeout = 9 }},
		{"bootstrap timeout", func(c *TorConfig) { c.BootstrapTimeout = 601 }},
		{"streams", func(c *TorConfig) { c.MaxStreamsPerCircuit = 9 }},
		{"intro points", func(c *TorConfig) { c.NumIntroPoints = 11 }},
		{"virtual port", func(c *TorConfig) { c.VirtualPort = 65536 }},
		{"rate", func(c *TorConfig) { c.BandwidthRate = "1MB; ExitRelay 1" }},
		{"burst", func(c *TorConfig) { c.BandwidthBurst = "" }},
		{"monthly", func(c *TorConfig) { c.MaxMonthlyBandwidth = "-1 GB" }},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			cfg := base
			test.update(&cfg)
			if err := ValidateTorConfig(cfg); err == nil {
				t.Fatal("invalid config was accepted")
			}
		})
	}
}

func TestValidateI2PConfigBoundariesAndInvalidValues(t *testing.T) {
	base := DefaultI2PConfig()
	base.SAMAddress = ""
	if err := ValidateI2PConfig(base); err != nil {
		t.Fatalf("empty SAM address should use default: %v", err)
	}
	tests := []struct {
		name   string
		update func(*I2PConfig)
	}{
		{"bad SAM address", func(c *I2PConfig) { c.SAMAddress = "not-an-address" }},
		{"bad virtual port", func(c *I2PConfig) { c.VirtualPort = 0 }},
		{"bad inbound length", func(c *I2PConfig) { c.InboundLength = 8 }},
		{"bad outbound length", func(c *I2PConfig) { c.OutboundLength = -1 }},
		{"bad inbound quantity", func(c *I2PConfig) { c.InboundQuantity = 0 }},
		{"bad outbound quantity", func(c *I2PConfig) { c.OutboundQuantity = 17 }},
		{"bad timeout", func(c *I2PConfig) { c.BootstrapTimeout = 601 }},
		{"bad signature", func(c *I2PConfig) { c.SignatureType = 256 }},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			cfg := base
			test.update(&cfg)
			if err := ValidateI2PConfig(cfg); err == nil {
				t.Fatal("invalid config was accepted")
			}
		})
	}
}

func TestPrivateOverlayFilesAndPaths(t *testing.T) {
	root := overlayTempDir(t)
	dir := filepath.Join(root, "secure")
	if err := ensurePrivateDir(dir); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0700 {
		t.Fatalf("directory mode = %o", info.Mode().Perm())
	}
	file := filepath.Join(dir, "key")
	if err := ensurePrivateFile(file, []byte("secret")); err != nil {
		t.Fatal(err)
	}
	info, err = os.Stat(file)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("file mode = %o", info.Mode().Perm())
	}
	data, err := os.ReadFile(file)
	if err != nil || string(data) != "secret" {
		t.Fatalf("file data = %q, %v", data, err)
	}
	if err := ensurePrivateLog(filepath.Join(dir, "service.log")); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	if err := ensurePrivateDir(link); err == nil {
		t.Fatal("symlink directory accepted")
	}
	if err := ensurePrivateDir(""); err == nil {
		t.Fatal("empty path accepted")
	}
}

func TestOverlayPortAndBinaryResolution(t *testing.T) {
	port, err := randomOverlayPort()
	if err != nil {
		t.Fatal(err)
	}
	if port < 64000 || port > 64999 {
		t.Fatalf("random port out of range: %d", port)
	}
	listener, err := allocateLoopbackListener()
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	address, ok := listener.Addr().(*net.TCPAddr)
	if !ok || !address.IP.IsLoopback() || address.Port < 64000 || address.Port > 64999 {
		t.Fatalf("unexpected loopback address: %v", listener.Addr())
	}
	root := overlayTempDir(t)
	binary := filepath.Join(root, "i2pd")
	if err := os.WriteFile(binary, []byte("binary"), 0600); err != nil {
		t.Fatal(err)
	}
	if got, err := resolveBinary(binary, nil, "i2pd"); err != nil || got != binary {
		t.Fatalf("configured binary = %q, %v", got, err)
	}
	if _, err := resolveBinary(filepath.Join(root, "missing"), nil, "i2pd"); err == nil {
		t.Fatal("missing configured binary accepted")
	}
	if _, err := resolveBinary(root, nil, "i2pd"); err == nil {
		t.Fatal("directory accepted as binary")
	}
	if got := sanitizeSAMAddress("  "); got != "127.0.0.1:7656" {
		t.Fatalf("default SAM address = %q", got)
	}
	if got := sanitizeSAMAddress(" 127.0.0.1:7657 "); got != "127.0.0.1:7657" {
		t.Fatalf("trimmed SAM address = %q", got)
	}
}

func overlayTempDir(t *testing.T) string {
	t.Helper()
	root := filepath.Join(os.TempDir(), "apimgr")
	if err := os.MkdirAll(root, 0700); err != nil {
		t.Fatal(err)
	}
	dir, err := os.MkdirTemp(root, "timezones-overlay-")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func TestTorBandwidthValidationAllowsDocumentedForms(t *testing.T) {
	for _, value := range []string{"0 bytes", "1 byte", "500 KB", "2 MB", "3 GB", "4 TB"} {
		cfg := DefaultTorConfig()
		cfg.BandwidthRate, cfg.BandwidthBurst = value, value
		if err := ValidateTorConfig(cfg); err != nil {
			t.Errorf("%q rejected: %v", value, err)
		}
	}
}

func TestManagerDisabledAndDiscoveryStates(t *testing.T) {
	torConfig := DefaultTorConfig()
	torConfig.Binary = filepath.Join(overlayTempDir(t), "missing")
	tor := NewTorManager(context.Background(), torConfig, Paths{}, nil)
	if err := tor.Start(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-tor.done:
	case <-time.After(2 * time.Second):
		t.Fatal("Tor discovery did not finish")
	}
	if got := tor.Status().State; got != StateDisabled {
		t.Fatalf("Tor state = %q", got)
	}
	if err := tor.Close(); err != nil {
		t.Fatal(err)
	}
	if err := tor.Close(); err != nil {
		t.Fatal(err)
	}

	i2p := NewI2PManager(context.Background(), DefaultI2PConfig(), Paths{}, nil)
	if err := i2p.Start(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-i2p.done:
	case <-time.After(2 * time.Second):
		t.Fatal("disabled I2P did not finish")
	}
	status := i2p.Status()
	if status.State != StateDisabled || status.Status != "disabled" {
		t.Fatalf("I2P disabled status = %+v", status)
	}
	if err := i2p.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestI2PInvalidConfigIsReportedWithoutProviderAccess(t *testing.T) {
	cfg := DefaultI2PConfig()
	cfg.Enabled, cfg.SAMAddress = true, "bad"
	manager := NewI2PManager(context.Background(), cfg, Paths{}, nil)
	if err := manager.Start(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-manager.done:
	case <-time.After(2 * time.Second):
		t.Fatal("invalid configuration did not finish")
	}
	status := manager.Status()
	if status.State != StateError || status.Status != "unavailable" || status.LastError == "" {
		t.Fatalf("invalid I2P status = %+v", status)
	}
	if err := manager.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestI2PBuildingMapsToClientStartingState(t *testing.T) {
	manager := NewI2PManager(context.Background(), DefaultI2PConfig(), Paths{}, nil)
	manager.setStatus(I2PStatus{Enabled: true, State: StateBuilding})
	status := manager.Status()
	if status.State != StateBuilding || status.Status != "starting" {
		t.Fatalf("building status mapping = %+v", status)
	}
	if err := manager.Close(); err != nil {
		t.Fatal(err)
	}
}
