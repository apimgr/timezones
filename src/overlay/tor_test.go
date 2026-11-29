package overlay

import (
	"context"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type fixedListener struct{ address net.Addr }

func (l fixedListener) Accept() (net.Conn, error) { return nil, io.EOF }
func (l fixedListener) Close() error              { return nil }
func (l fixedListener) Addr() net.Addr            { return l.address }

func TestRenderTorConfigEnforcesIsolationAndSettings(t *testing.T) {
	cfg := DefaultTorConfig()
	paths := Paths{Data: "/secure/data", Logs: "/secure/log"}
	rendered := renderTorConfig(cfg, paths, "/secure/data/tor/site", 64020)
	for _, required := range []string{"ControlPort 127.0.0.1:auto", "SocksPort 0", "SafeLogging 1", "ExitRelay 0", "ExitPolicy reject *:*", "ORPort 0", "DirPort 0", "PublishServerDescriptor 0", "HiddenServicePort 80 127.0.0.1:64020", "AccountingMax 100 GB"} {
		if !strings.Contains(rendered, required) {
			t.Errorf("torrc missing %q", required)
		}
	}
	if strings.Contains(rendered, "9050") || strings.Contains(rendered, "9051") {
		t.Fatal("torrc uses a system Tor port")
	}
	cfg.UseNetwork, cfg.SafeLogging, cfg.CloseCircuitOnStreamLimit = true, false, false
	cfg.MaxMonthlyBandwidth = "unlimited"
	rendered = renderTorConfig(cfg, paths, "/secure/data/tor/site", 64021)
	for _, required := range []string{"SocksPort 127.0.0.1:auto", "SafeLogging 0", "HiddenServiceMaxStreamsCloseCircuit 0"} {
		if !strings.Contains(rendered, required) {
			t.Errorf("torrc missing %q", required)
		}
	}
	if strings.Contains(rendered, "AccountingMax") {
		t.Fatal("unlimited bandwidth emitted an accounting cap")
	}
}

func TestTorPathQuotingAndListenerValidation(t *testing.T) {
	quoted := quoteTorPath("/tmp/a\"b\nfile")
	if strings.ContainsAny(quoted, "\n\r") || !strings.Contains(quoted, `\"`) {
		t.Fatalf("unsafe quoted path: %q", quoted)
	}
	good := fixedListener{address: &net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 64001}}
	if port, err := listenerPort(good); err != nil || port != 64001 {
		t.Fatalf("valid listener = %d, %v", port, err)
	}
	for _, address := range []net.Addr{&net.TCPAddr{IP: net.ParseIP("0.0.0.0"), Port: 64001}, &net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 80}, &net.UnixAddr{Name: "test", Net: "unix"}} {
		if _, err := listenerPort(fixedListener{address: address}); err == nil {
			t.Errorf("invalid listener accepted: %v", address)
		}
	}
}

func TestTorLogPathEscaping(t *testing.T) {
	got := torLogPath(`/tmp/tor logs/a"b.log`)
	if got != `/tmp/tor\ logs/a\"b.log` {
		t.Fatalf("tor log path = %q", got)
	}
}

func TestControlPortAndHostnamePolling(t *testing.T) {
	root := overlayTempDir(t)
	controlFile := filepath.Join(root, "control_port")
	if err := os.WriteFile(controlFile, []byte("partial"), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := waitControlPort(ctx, nil, make(chan error), controlFile, time.Second); err == nil {
		t.Fatal("canceled control-port wait succeeded")
	}
	if err := os.WriteFile(controlFile, []byte("PORT=0.0.0.0:9051\n"), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel = context.WithCancel(context.Background())
	cancel()
	if _, err := waitControlPort(ctx, nil, make(chan error), controlFile, time.Second); err == nil {
		t.Fatal("non-loopback control port was accepted")
	}
	if err := os.WriteFile(controlFile, []byte("PORT=127.0.0.1:64033\n"), 0600); err != nil {
		t.Fatal(err)
	}
	address, err := waitControlPort(context.Background(), nil, make(chan error), controlFile, time.Second)
	if err != nil || address != "127.0.0.1:64033" {
		t.Fatalf("control port = %q, %v", address, err)
	}
	hostnamePath := filepath.Join(root, "hostname")
	if err := os.WriteFile(hostnamePath, []byte("not an onion\n"), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel = context.WithCancel(context.Background())
	cancel()
	if _, err := waitHostname(ctx, hostnamePath); err == nil {
		t.Fatal("invalid hostname was accepted")
	}
	want := strings.Repeat("a", 56) + ".onion\n"
	if err := os.WriteFile(hostnamePath, []byte(want), 0600); err != nil {
		t.Fatal(err)
	}
	got, err := waitHostname(context.Background(), hostnamePath)
	if err != nil || got != strings.TrimSpace(want) {
		t.Fatalf("hostname = %q, %v", got, err)
	}
}

func TestTorEventTailAndCircuitConnection(t *testing.T) {
	if got := safeTorEvent("NOTICE COOKIE=secret PASSWORD=hidden rest"); got != "NOTICE COOKIE=[redacted] PASSWORD=[redacted] rest" {
		t.Fatalf("unsafe event = %q", got)
	}
	buffer := newTailBuffer(5)
	n, err := buffer.Write([]byte("abcdef"))
	if err != nil || n != 6 {
		t.Fatalf("tail write = %d, %v", n, err)
	}
	if got := buffer.String(); got != "bcdef" {
		t.Fatalf("tail = %q", got)
	}
	serverConn, clientConn := net.Pipe()
	defer serverConn.Close()
	defer clientConn.Close()
	wrapped := &torCircuitConn{Conn: serverConn}
	go func() { _, _ = clientConn.Write([]byte("X")) }()
	var first [1]byte
	if _, err := wrapped.Read(first[:]); err != nil || first[0] != 'X' {
		t.Fatalf("primed read = %q, %v", first, err)
	}
	if wrapped.RemoteAddr().Network() != "tor" {
		t.Fatalf("remote network = %q", wrapped.RemoteAddr().Network())
	}
	if TorCircuitID(serverConn) != "" {
		t.Fatal("plain connection returned a circuit id")
	}
}

func TestTorHTTPClientAndManagerCloseBeforeStart(t *testing.T) {
	service := &TorService{}
	client := service.GetHTTPClient(true)
	if client.Timeout != 30*time.Second || client.Transport != nil {
		t.Fatalf("unexpected direct client: %+v", client)
	}
	manager := NewTorManager(context.Background(), DefaultTorConfig(), Paths{}, nil)
	if err := manager.Close(); err != nil {
		t.Fatal(err)
	}
	if manager.Status().State != StateDisabled {
		t.Fatalf("closed manager state = %q", manager.Status().State)
	}
}
