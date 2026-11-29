package overlay

import (
	"context"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/textproto"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cretz/bine/control"
	"github.com/pires/go-proxyproto"
	"golang.org/x/net/proxy"
)

var controlPortPattern = regexp.MustCompile(`^PORT=(127\.0\.0\.1:[0-9]{1,5})\n$`)
var onionHostnamePattern = regexp.MustCompile(`^[a-z2-7]{56}\.onion$`)
var bootstrapProgressPattern = regexp.MustCompile(`PROGRESS=([0-9]{1,3})`)

// TorService represents one managed Tor process, authenticated control
// connection, hidden-service listener, and optional outbound SOCKS dialer.
type TorService struct {
	cmd          *exec.Cmd
	ctrl         *control.Conn
	listener     net.Listener
	exited       chan error
	onionAddress string
	backendPort  int
	dialer       proxy.ContextDialer
	stdoutTail   *tailBuffer
}

type torBackendListener struct {
	inner net.Listener
}

type torCircuitConn struct {
	net.Conn
	mu        sync.Mutex
	primeOnce sync.Once
	firstByte byte
	hasByte   bool
	readErr   error
	circuitID string
}

type torAddress string

func (torAddress) Network() string  { return "tor" }
func (a torAddress) String() string { return string(a) }

// TorCircuitID returns the opaque rendezvous circuit identifier carried in the
// low 32 bits of Tor's PROXY v1 source IPv6 address. It never returns an IP.
func TorCircuitID(conn net.Conn) string {
	if torConn, ok := conn.(*torCircuitConn); ok {
		return torConn.id()
	}
	if torConn, ok := conn.(interface{ TorCircuitID() string }); ok {
		return torConn.TorCircuitID()
	}
	return ""
}

func (c *torCircuitConn) Read(buffer []byte) (int, error) {
	c.prime()
	c.mu.Lock()
	if c.hasByte && len(buffer) > 0 {
		buffer[0] = c.firstByte
		c.hasByte = false
		c.mu.Unlock()
		return 1, nil
	}
	readErr := c.readErr
	c.mu.Unlock()
	if readErr != nil {
		return 0, readErr
	}
	return c.Conn.Read(buffer)
}

func (c *torCircuitConn) RemoteAddr() net.Addr {
	c.prime()
	if id := c.id(); id != "" {
		return torAddress("tor:" + id)
	}
	return torAddress("tor")
}

func (c *torCircuitConn) prime() {
	c.primeOnce.Do(func() {
		var first [1]byte
		n, err := c.Conn.Read(first[:])
		c.mu.Lock()
		if n == 1 {
			c.firstByte, c.hasByte = first[0], true
		}
		c.readErr = err
		c.mu.Unlock()
		c.captureCircuitID()
	})
}

func (c *torCircuitConn) TorCircuitID() string { return c.id() }

func (c *torCircuitConn) id() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.circuitID
}

func (c *torCircuitConn) captureCircuitID() {
	proxyConn, ok := c.Conn.(*proxyproto.Conn)
	if !ok {
		return
	}
	header := proxyConn.ProxyHeader()
	if header == nil || header.Version != 1 {
		return
	}
	address, ok := header.SourceAddr.(*net.TCPAddr)
	if !ok || address.IP.To16() == nil {
		return
	}
	ip := address.IP.To16()
	if address.IP.To4() != nil {
		return
	}
	id := strconv.FormatUint(uint64(uint32(ip[12])<<24|uint32(ip[13])<<16|uint32(ip[14])<<8|uint32(ip[15])), 10)
	c.mu.Lock()
	c.circuitID = id
	c.mu.Unlock()
}

func (l *torBackendListener) Accept() (net.Conn, error) {
	conn, err := l.inner.Accept()
	if err != nil {
		return nil, err
	}
	proxied, ok := conn.(*proxyproto.Conn)
	if !ok {
		_ = conn.Close()
		return nil, fmt.Errorf("tor backend connection did not use PROXY protocol")
	}
	return &torCircuitConn{Conn: proxied}, nil
}

func (l *torBackendListener) Close() error   { return l.inner.Close() }
func (l *torBackendListener) Addr() net.Addr { return l.inner.Addr() }

type tailBuffer struct {
	mu    sync.Mutex
	value []byte
	limit int
}

func newTailBuffer(limit int) *tailBuffer { return &tailBuffer{limit: limit} }

func (b *tailBuffer) Write(value []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.value = append(b.value, value...)
	if len(b.value) > b.limit {
		b.value = append([]byte(nil), b.value[len(b.value)-b.limit:]...)
	}
	return len(value), nil
}

func (b *tailBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return strings.TrimSpace(string(b.value))
}

func (m *TorManager) run() {
	defer close(m.done)
	binary, err := resolveBinary(m.cfg.Binary, []string{"/usr/bin/tor", "/usr/sbin/tor", "/usr/local/bin/tor", "/opt/homebrew/bin/tor"}, "tor")
	if err != nil {
		log.Printf("INFO: Tor hidden service disabled: %v", err)
		m.setStatus(TorStatus{State: StateDisabled, LastError: err.Error()})
		return
	}
	m.setStatus(TorStatus{Enabled: true, State: StateStarting})
	if err := ValidateTorConfig(m.cfg); err != nil {
		m.setStatus(TorStatus{Enabled: true, State: StateError, LastError: err.Error()})
		log.Printf("WARN: Tor configuration is invalid: %v", err)
		return
	}
	backoff := 5 * time.Second
	for m.ctx.Err() == nil {
		m.setStatus(TorStatus{Enabled: true, State: StateStarting})
		listener, err := allocateLoopbackListener()
		if err == nil {
			backend := &torBackendListener{inner: &proxyproto.Listener{Listener: listener, ReadHeaderTimeout: 5 * time.Second}}
			if m.serve != nil {
				m.serve(backend)
			}
			var service *TorService
			service, err = startTor(m.ctx, m.cfg, m.paths, binary, backend, func(status TorStatus) { m.setStatus(status) })
			if err == nil {
				m.mu.Lock()
				m.service = service
				m.mu.Unlock()
				m.setStatus(TorStatus{Enabled: true, State: StateRunning, Running: true, PID: processID(service.cmd), Version: service.torVersion(), OnionAddress: service.onionAddress, BackendPort: service.backendPort, BootstrapPercent: 100, CircuitEstablished: true})
				backoff = 5 * time.Second
				if m.monitor(service) {
					m.clearService(service)
					continue
				}
				m.clearService(service)
				return
			}
			_ = backend.Close()
		}
		if m.ctx.Err() != nil {
			return
		}
		m.setStatus(TorStatus{Enabled: true, State: StateError, LastError: err.Error()})
		log.Printf("WARN: Tor hidden service unavailable: %v", err)
		if !sleepContext(m.ctx, backoff) {
			return
		}
		backoff = min(backoff*2, 5*time.Minute)
	}
}

func (m *TorManager) monitor(service *TorService) bool {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-m.ctx.Done():
			_ = service.Close()
			return false
		case err := <-service.exited:
			log.Printf("WARN: Tor process exited; restarting: %v", err)
			return true
		case <-ticker.C:
			if err := service.checkHealth(); err != nil {
				log.Printf("WARN: Tor control connection lost; restarting: %v", err)
				return true
			}
			status := m.Status()
			status.CircuitEstablished = service.circuitEstablished()
			m.setStatus(status)
		}
	}
}

func (m *TorManager) clearService(service *TorService) {
	_ = service.Close()
	m.mu.Lock()
	if m.service == service {
		m.service = nil
	}
	m.mu.Unlock()
}

func startTor(ctx context.Context, cfg TorConfig, paths Paths, binary string, listener net.Listener, update func(TorStatus)) (*TorService, error) {
	if err := ValidateTorConfig(cfg); err != nil {
		return nil, err
	}
	if err := ensurePrivateDir(filepath.Join(paths.Config, "tor")); err != nil {
		return nil, fmt.Errorf("create Tor config directory: %w", err)
	}
	torDataDir := filepath.Join(paths.Data, "tor")
	hsDir := filepath.Join(torDataDir, "site")
	if err := ensurePrivateDir(torDataDir); err != nil {
		return nil, fmt.Errorf("create Tor data directory: %w", err)
	}
	if err := ensurePrivateDir(hsDir); err != nil {
		return nil, fmt.Errorf("create Tor hidden-service directory: %w", err)
	}
	if err := ensurePrivateDir(paths.Logs); err != nil {
		return nil, fmt.Errorf("create Tor log directory: %w", err)
	}
	if err := ensurePrivateLog(filepath.Join(paths.Logs, "tor.log")); err != nil {
		return nil, fmt.Errorf("prepare Tor log file: %w", err)
	}
	backendPort, err := listenerPort(listener)
	if err != nil {
		return nil, err
	}
	torrcPath := filepath.Join(paths.Config, "tor", "torrc")
	if err := ensurePrivateFile(torrcPath, []byte(renderTorConfig(cfg, paths, hsDir, backendPort))); err != nil {
		return nil, fmt.Errorf("write torrc %s: %w", torrcPath, err)
	}
	pidPath := filepath.Join(torDataDir, "tor.pid")
	reapStaleProcess(pidPath, binary)
	if err := removePIDFile(filepath.Join(torDataDir, "control_port")); err != nil {
		return nil, err
	}
	service := &TorService{listener: listener, backendPort: backendPort, stdoutTail: newTailBuffer(16 * 1024)}
	cmd := exec.Command(binary, "-f", torrcPath)
	setParentDeathSignal(cmd)
	cmd.Stdout, cmd.Stderr = service.stdoutTail, service.stdoutTail
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start tor: %w", err)
	}
	service.cmd = cmd
	service.exited = make(chan error, 1)
	go func() {
		service.exited <- cmd.Wait()
		close(service.exited)
	}()
	controlPath := filepath.Join(torDataDir, "control_port")
	controlAddress, err := waitControlPort(ctx, cmd, service.exited, controlPath, time.Duration(cfg.StartupTimeout)*time.Second)
	if err != nil {
		_ = service.Close()
		return nil, fmt.Errorf("tor control port (%s): %w; stderr: %s", torrcPath, err, service.stdoutTail.String())
	}
	ctrl, err := dialTorControl(ctx, controlAddress)
	if err != nil {
		_ = service.Close()
		return nil, fmt.Errorf("connect to Tor control port: %w", err)
	}
	service.ctrl = ctrl
	bootstrapContext, cancel := context.WithTimeout(ctx, time.Duration(cfg.BootstrapTimeout)*time.Second)
	defer cancel()
	if err := bootstrapTor(bootstrapContext, ctrl, func(progress int) {
		update(TorStatus{Enabled: true, State: StateStarting, Running: true, PID: processID(cmd), BackendPort: backendPort, BootstrapPercent: progress})
	}); err != nil {
		_ = service.Close()
		return nil, fmt.Errorf("tor bootstrap: %w", err)
	}
	hostnamePath := filepath.Join(hsDir, "hostname")
	address, err := waitHostname(bootstrapContext, hostnamePath)
	if err != nil {
		_ = service.Close()
		return nil, fmt.Errorf("wait for Tor hostname: %w", err)
	}
	service.onionAddress = address
	if cfg.UseNetwork {
		service.startOutboundDialer()
	}
	service.waitDescriptorUploaded(ctx)
	return service, nil
}

func listenerPort(listener net.Listener) (int, error) {
	address, ok := listener.Addr().(*net.TCPAddr)
	if !ok || !address.IP.IsLoopback() || address.Port < 64000 || address.Port > 64999 {
		return 0, fmt.Errorf("overlay listener must use a reserved loopback port in 64000..64999")
	}
	return address.Port, nil
}

func renderTorConfig(cfg TorConfig, paths Paths, hsDir string, backendPort int) string {
	socks := "SocksPort 0"
	if cfg.UseNetwork {
		socks = "SocksPort 127.0.0.1:auto"
	}
	safeLogging := "1"
	if !cfg.SafeLogging {
		safeLogging = "0"
	}
	closeOnLimit := "0"
	if cfg.CloseCircuitOnStreamLimit {
		closeOnLimit = "1"
	}
	accounting := ""
	if cfg.MaxMonthlyBandwidth != "" && cfg.MaxMonthlyBandwidth != "unlimited" {
		accounting = "AccountingStart month 1 00:00\nAccountingMax " + cfg.MaxMonthlyBandwidth
	}
	dataDir := filepath.Join(paths.Data, "tor")
	return fmt.Sprintf("DataDirectory %s\nPidFile %s\nControlPort 127.0.0.1:auto\nControlPortWriteToFile %s\nCookieAuthentication 1\nDisableNetwork 1\n__OwningControllerProcess %d\n%s\nSafeLogging %s\nMaxCircuitDirtiness 600\nMaxClientCircuitsPending %d\nLearnCircuitBuildTimeout 0\nCircuitBuildTimeout %d\nBandwidthRate %s\nBandwidthBurst %s\n%s\nExitRelay 0\nExitPolicy reject *:*\nORPort 0\nDirPort 0\nPublishServerDescriptor 0\nVanguardsLiteEnabled 1\nHiddenServiceSingleHopMode 0\nFetchDirInfoEarly 1\nFetchDirInfoExtraEarly 1\nDisableDebuggerAttachment 1\nLog notice file %s\nHiddenServiceDir %s\nHiddenServiceVersion 3\nHiddenServiceNumIntroductionPoints %d\nHiddenServiceMaxStreams %d\nHiddenServiceMaxStreamsCloseCircuit %s\nHiddenServicePort %d 127.0.0.1:%d\nHiddenServiceExportCircuitID haproxy\n",
		quoteTorPath(dataDir), quoteTorPath(filepath.Join(dataDir, "tor.pid")), quoteTorPath(filepath.Join(dataDir, "control_port")), os.Getpid(), socks,
		safeLogging, cfg.MaxCircuits, cfg.CircuitTimeout, cfg.BandwidthRate, cfg.BandwidthBurst, accounting,
		torLogPath(filepath.Join(paths.Logs, "tor.log")), quoteTorPath(hsDir), cfg.NumIntroPoints,
		cfg.MaxStreamsPerCircuit, closeOnLimit, cfg.VirtualPort, backendPort)
}

func quoteTorPath(path string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", "", "\r", "").Replace(path) + `"`
}

// Tor's Log directive requires its file path as an escaped, unquoted token.
func torLogPath(path string) string {
	return strings.NewReplacer(`\`, `\\`, `"`, `\"`, " ", `\ `, "\n", "", "\r", "").Replace(path)
}

func waitControlPort(ctx context.Context, cmd *exec.Cmd, exited <-chan error, path string, timeout time.Duration) (string, error) {
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case err := <-exited:
			if err == nil {
				err = fmt.Errorf("process exited successfully before control port opened")
			}
			return "", fmt.Errorf("tor process exited before opening control port: %w", err)
		default:
		}
		if content, err := os.ReadFile(path); err == nil {
			if match := controlPortPattern.FindSubmatch(content); match != nil {
				address := string(match[1])
				host, port, splitErr := net.SplitHostPort(address)
				portNumber, parseErr := strconv.Atoi(port)
				if splitErr == nil && host == "127.0.0.1" && parseErr == nil && portNumber >= 1 && portNumber <= 65535 {
					return address, nil
				}
			}
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-deadline.C:
			return "", fmt.Errorf("control_port file not ready after %s", timeout)
		case <-ticker.C:
		}
	}
}

func dialTorControl(ctx context.Context, address string) (*control.Conn, error) {
	connectContext, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	connection, err := (&net.Dialer{}).DialContext(connectContext, "tcp", address)
	if err != nil {
		return nil, err
	}
	ctrl := control.NewConn(textproto.NewConn(connection))
	if err := ctrl.Authenticate(""); err != nil {
		_ = ctrl.Close()
		return nil, err
	}
	return ctrl, nil
}

func bootstrapTor(ctx context.Context, ctrl *control.Conn, progress func(int)) error {
	events := make(chan control.Event, 64)
	if err := ctrl.AddEventListener(events, control.EventCodeStatusClient, control.EventCodeHSDesc); err != nil {
		return err
	}
	eventCtx, stopEvents := context.WithCancel(ctx)
	defer func() {
		stopEvents()
		_ = ctrl.RemoveEventListener(events, control.EventCodeStatusClient, control.EventCodeHSDesc)
	}()
	go func() { _ = ctrl.HandleEvents(eventCtx) }()
	if err := ctrl.SetConf(&control.KeyVal{Key: "DisableNetwork", Val: "0"}); err != nil {
		return err
	}
	if pct, err := torBootstrapProgress(ctrl); err == nil {
		progress(pct)
		if pct == 100 {
			return nil
		}
	}
	ticker := time.NewTicker(1 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case event := <-events:
			if event != nil && event.Code() == control.EventCodeStatusClient {
				text := fmt.Sprint(event)
				if strings.Contains(text, "SEVERITY=ERR") || strings.Contains(text, "SEVERITY=WARN") {
					log.Printf("DEBUG: Tor status event while bootstrapping: %s", safeTorEvent(text))
				}
				if match := bootstrapProgressPattern.FindStringSubmatch(text); match != nil {
					pct, _ := strconv.Atoi(match[1])
					progress(min(pct, 100))
					if pct >= 100 {
						return nil
					}
				}
			}
		case <-ticker.C:
			pct, err := torBootstrapProgress(ctrl)
			if err == nil {
				progress(pct)
				if pct >= 100 {
					return nil
				}
			}
		}
	}
}

func torBootstrapProgress(ctrl *control.Conn) (int, error) {
	entries, err := ctrl.GetInfo("status/bootstrap-phase")
	if err != nil || len(entries) == 0 {
		return 0, err
	}
	match := bootstrapProgressPattern.FindStringSubmatch(entries[0].Val)
	if match == nil {
		return 0, nil
	}
	progress, err := strconv.Atoi(match[1])
	if err != nil {
		return 0, err
	}
	return min(progress, 100), nil
}

func safeTorEvent(value string) string {
	for _, secret := range []string{"COOKIE=", "PASSWORD=", "ONION_KEY="} {
		for offset := 0; ; {
			relative := strings.Index(value[offset:], secret)
			if relative < 0 {
				break
			}
			start := offset + relative
			end := start + len(secret)
			for end < len(value) && value[end] != ' ' && value[end] != '\t' && value[end] != '\r' && value[end] != '\n' {
				end++
			}
			value = value[:start] + secret + "[redacted]" + value[end:]
			offset = start + len(secret) + len("[redacted]")
		}
	}
	return value
}

func waitHostname(ctx context.Context, path string) (string, error) {
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		if content, err := os.ReadFile(path); err == nil {
			address := strings.TrimSpace(string(content))
			if onionHostnamePattern.MatchString(address) {
				return address, nil
			}
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-ticker.C:
		}
	}
}

func (s *TorService) waitDescriptorUploaded(ctx context.Context) {
	events := make(chan control.Event, 64)
	if err := s.ctrl.AddEventListener(events, control.EventCodeHSDesc); err != nil {
		log.Printf("WARN: unable to monitor Tor descriptor upload: %v", err)
		return
	}
	eventContext, cancel := context.WithCancel(ctx)
	defer cancel()
	defer s.ctrl.RemoveEventListener(events, control.EventCodeHSDesc)
	go func() { _ = s.ctrl.HandleEvents(eventContext) }()
	deadline := time.NewTimer(60 * time.Second)
	defer deadline.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case event := <-events:
			if event != nil && event.Code() == control.EventCodeHSDesc && strings.Contains(fmt.Sprint(event), "UPLOADED") {
				return
			}
		case <-deadline.C:
			log.Printf("WARN: Tor hidden-service descriptor upload is still pending")
			return
		}
	}
}

func (s *TorService) startOutboundDialer() {
	entries, err := s.ctrl.GetInfo("net/listeners/socks")
	if err != nil || len(entries) == 0 {
		log.Printf("WARN: failed to read Tor SOCKS listener: %v", err)
		return
	}
	address := strings.TrimSpace(entries[0].Val)
	host, port, err := net.SplitHostPort(address)
	if err != nil || host != "127.0.0.1" || port == "" {
		log.Printf("WARN: Tor SOCKS listener is not a loopback address")
		return
	}
	dialer, err := proxy.SOCKS5("tcp", address, nil, proxy.Direct)
	if err != nil {
		log.Printf("WARN: failed to create Tor SOCKS dialer: %v", err)
		return
	}
	contextDialer, ok := dialer.(proxy.ContextDialer)
	if !ok {
		log.Printf("WARN: Tor SOCKS dialer does not support context cancellation")
		return
	}
	s.dialer = contextDialer
}

func (s *TorService) GetHTTPClient(useTor bool) *http.Client {
	if !useTor || s.dialer == nil {
		return &http.Client{Timeout: 30 * time.Second}
	}
	return &http.Client{Timeout: 60 * time.Second, Transport: &http.Transport{DialContext: s.dialer.DialContext}}
}

func (s *TorService) torVersion() string {
	entries, err := s.ctrl.GetInfo("version")
	if err != nil || len(entries) == 0 {
		return ""
	}
	return entries[0].Val
}

func (s *TorService) checkHealth() error {
	if s.ctrl == nil {
		return fmt.Errorf("tor control connection is unavailable")
	}
	_, err := s.ctrl.GetInfo("version")
	return err
}

func (s *TorService) circuitEstablished() bool {
	entries, err := s.ctrl.GetInfo("status/circuit-established")
	return err == nil && len(entries) > 0 && strings.EqualFold(strings.TrimSpace(entries[0].Val), "1")
}

// Close gracefully stops Tor before closing the backend listener.
func (s *TorService) Close() error {
	if s.cmd != nil && s.cmd.Process != nil {
		if s.ctrl != nil {
			_ = s.ctrl.Signal("SHUTDOWN")
			_ = s.ctrl.Close()
			s.ctrl = nil
		}
		select {
		case <-s.exited:
		case <-time.After(10 * time.Second):
			_ = terminateProcess(s.cmd.Process)
			select {
			case <-s.exited:
			case <-time.After(5 * time.Second):
				_ = s.cmd.Process.Kill()
				<-s.exited
			}
		}
	}
	if s.listener != nil {
		return s.listener.Close()
	}
	return nil
}

func sleepContext(ctx context.Context, duration time.Duration) bool {
	timer := time.NewTimer(duration)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

var _ io.Writer = (*tailBuffer)(nil)
