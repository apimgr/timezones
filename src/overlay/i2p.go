package overlay

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/base32"
	"encoding/base64"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const i2pBase64 = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-~"

// I2PService owns one SAMv3 session, its forwarding socket, backend listener,
// and optional dedicated i2pd process.
type I2PService struct {
	cmd         *exec.Cmd
	control     net.Conn
	forward     net.Conn
	listener    net.Listener
	backendPort int
	provider    string
	address     string
	exited      chan error
	controlGone chan struct{}
	forwardGone chan struct{}
}

type samReply struct {
	command, action string
	values          map[string]string
}

func parseSAMReply(line string) *samReply {
	parts := strings.Fields(line)
	if len(parts) < 2 {
		return nil
	}
	r := &samReply{command: parts[0], action: parts[1], values: make(map[string]string)}
	if i := strings.Index(line, `MESSAGE="`); i >= 0 {
		message := strings.TrimSpace(line[i+len(`MESSAGE=`):])
		r.values["MESSAGE"] = strings.Trim(message, `"`)
		line = strings.TrimSpace(line[:i])
		parts = strings.Fields(line)
	}
	if len(parts) < 2 {
		return nil
	}
	r.command, r.action = parts[0], parts[1]
	for _, part := range parts[2:] {
		k, v, ok := strings.Cut(part, "=")
		if ok {
			r.values[k] = v
		}
	}
	return r
}

func samCommand(conn net.Conn, reader *bufio.Reader, command string) (*samReply, error) {
	return samCommandTimeout(conn, reader, 10*time.Second, command)
}
func samCommandTimeout(conn net.Conn, reader *bufio.Reader, timeout time.Duration, command string) (*samReply, error) {
	_ = conn.SetDeadline(time.Now().Add(timeout))
	defer conn.SetDeadline(time.Time{})
	if _, err := io.WriteString(conn, command+"\n"); err != nil {
		return nil, fmt.Errorf("SAM write: %w", err)
	}
	line, err := reader.ReadString('\n')
	if err != nil {
		return nil, fmt.Errorf("SAM read: %w", err)
	}
	r := parseSAMReply(strings.TrimSpace(line))
	if r == nil {
		return nil, fmt.Errorf("invalid SAM reply")
	}
	return r, nil
}

func samDial(ctx context.Context, address string) (net.Conn, *bufio.Reader, error) {
	conn, err := (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "tcp", address)
	if err != nil {
		return nil, nil, err
	}
	reader := bufio.NewReader(conn)
	r, err := samCommandTimeout(conn, reader, 5*time.Second, "HELLO VERSION MIN=3.1 MAX=3.3")
	if err != nil || r.command != "HELLO" || r.values["RESULT"] != "OK" {
		_ = conn.Close()
		if err == nil {
			err = fmt.Errorf("SAM HELLO failed: %s %s", r.values["RESULT"], r.values["MESSAGE"])
		}
		return nil, nil, err
	}
	return conn, reader, nil
}

func (m *I2PManager) run() {
	defer close(m.done)
	if !m.cfg.Enabled {
		m.setStatus(I2PStatus{Enabled: false, Provider: "none", State: StateDisabled})
		return
	}
	if err := ValidateI2PConfig(m.cfg); err != nil {
		m.setStatus(I2PStatus{Enabled: true, State: StateError, LastError: err.Error()})
		return
	}
	var binary string
	var binaryErr error
	if m.cfg.Binary != "" {
		binary, binaryErr = resolveBinary(m.cfg.Binary, nil, "i2pd")
	} else {
		binary, binaryErr = resolveBinary("", []string{"/usr/bin/i2pd", "/usr/sbin/i2pd", "/usr/local/bin/i2pd", "/opt/homebrew/bin/i2pd"}, "i2pd")
	}
	provider := "sam"
	samAddress := sanitizeSAMAddress(m.cfg.SAMAddress)
	if binaryErr == nil {
		provider = "i2pd"
	} else if !samReachable(m.ctx, samAddress) {
		m.setStatus(I2PStatus{Enabled: false, Provider: "none", State: StateNoProvider, LastError: "no i2pd binary or reachable SAM bridge"})
		log.Printf("WARN: I2P enabled but no provider is available")
		return
	}
	backoff := 5 * time.Second
	for m.ctx.Err() == nil {
		m.setStatus(I2PStatus{Enabled: true, Provider: provider, State: StateStarting})
		listener, err := allocateLoopbackListener()
		var cmd *exec.Cmd
		if err == nil && provider == "i2pd" {
			samAddress, cmd, err = startI2PD(m.ctx, m.cfg, m.paths, binary)
		}
		var svc *I2PService
		if err == nil && m.serve != nil {
			m.serve(listener)
		}
		if err == nil {
			m.setStatus(I2PStatus{Enabled: true, Provider: provider, State: StateBuilding, BackendPort: listener.Addr().(*net.TCPAddr).Port})
		}
		if err == nil {
			svc, err = startSAMEepsite(m.ctx, m.cfg, samAddress, m.paths, listener, provider, cmd)
		}
		if err == nil {
			m.mu.Lock()
			m.service = svc
			m.mu.Unlock()
			m.setStatus(I2PStatus{Enabled: true, Running: true, Provider: provider, PID: processID(svc.cmd), State: StateRunning, Address: svc.address, BackendPort: svc.backendPort})
			backoff = 5 * time.Second
			if m.monitor(svc) {
				m.clearService(svc)
				continue
			}
			m.clearService(svc)
			return
		}
		if listener != nil {
			_ = listener.Close()
		}
		if cmd != nil && cmd.Process != nil {
			_ = terminateProcess(cmd.Process)
			_, _ = cmd.Process.Wait()
		}
		if m.ctx.Err() != nil {
			return
		}
		log.Printf("WARN: I2P eepsite unavailable: %v", err)
		m.setStatus(I2PStatus{Enabled: true, Provider: provider, State: StateError, LastError: err.Error()})
		if !sleepContext(m.ctx, backoff) {
			return
		}
		backoff = min(backoff*2, 5*time.Minute)
	}
}

func samReachable(ctx context.Context, address string) bool {
	c, _, err := samDial(ctx, address)
	if err != nil {
		return false
	}
	_, _ = io.WriteString(c, "QUIT\n")
	_ = c.Close()
	return true
}

func startI2PD(ctx context.Context, cfg I2PConfig, paths Paths, binary string) (string, *exec.Cmd, error) {
	confDir := filepath.Join(paths.Config, "i2p")
	dataDir := filepath.Join(paths.Data, "i2p")
	siteDir := filepath.Join(dataDir, "site")
	for _, p := range []string{confDir, dataDir, siteDir, paths.Logs, filepath.Join(confDir, "tunnels.d")} {
		if err := ensurePrivateDir(p); err != nil {
			return "", nil, err
		}
	}
	listener, err := allocateLoopbackListener()
	if err != nil {
		return "", nil, err
	}
	samPort := listener.Addr().(*net.TCPAddr).Port
	_ = listener.Close()
	conf := fmt.Sprintf("daemon = false\nipv4 = true\nipv6 = false\nnotransit = true\nfloodfill = false\nlog = file\nlogfile = %s\nloglevel = warn\n\n[http]\nenabled = false\n[httpproxy]\nenabled = false\n[socksproxy]\nenabled = false\n[sam]\nenabled = true\naddress = 127.0.0.1\nport = %d\n[bob]\nenabled = false\n[i2cp]\nenabled = false\n[i2pcontrol]\nenabled = false\n[upnp]\nenabled = false\n", filepath.Join(paths.Logs, "i2pd.log"), samPort)
	confPath := filepath.Join(confDir, "i2pd.conf")
	if err := ensurePrivateFile(confPath, []byte(conf)); err != nil {
		return "", nil, err
	}
	if err := ensurePrivateFile(filepath.Join(confDir, "tunnels.conf"), nil); err != nil {
		return "", nil, err
	}
	logPath := filepath.Join(paths.Logs, "i2pd.log")
	f, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return "", nil, err
	}
	_ = f.Chmod(0600)
	pidPath := filepath.Join(dataDir, "i2pd.pid")
	reapStaleProcess(pidPath, binary)
	_ = removePIDFile(pidPath)
	tunConf := filepath.Join(confDir, "tunnels.conf")
	tunDir := filepath.Join(confDir, "tunnels.d")
	if err := ensurePrivateFile(tunConf, nil); err != nil {
		_ = f.Close()
		return "", nil, err
	}
	cmd := exec.Command(binary, "--conf", confPath, "--tunconf", tunConf, "--tunnelsdir", tunDir, "--datadir", dataDir, "--pidfile", pidPath)
	setParentDeathSignal(cmd)
	cmd.Stdout = f
	cmd.Stderr = f
	if err := cmd.Start(); err != nil {
		_ = f.Close()
		return "", nil, err
	}
	_ = f.Close()
	address := net.JoinHostPort("127.0.0.1", strconv.Itoa(samPort))
	deadline := time.NewTimer(60 * time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		if c, _, e := samDial(ctx, address); e == nil {
			_, _ = io.WriteString(c, "QUIT\n")
			_ = c.Close()
			return address, cmd, nil
		}
		select {
		case <-ctx.Done():
			stopUnwaitedCommand(cmd)
			return "", nil, ctx.Err()
		case <-deadline.C:
			stopUnwaitedCommand(cmd)
			return "", nil, fmt.Errorf("i2pd SAM did not become ready within 60 seconds")
		case <-ticker.C:
			if !processMatches(cmd.Process.Pid, binary) {
				_, _ = cmd.Process.Wait()
				return "", nil, fmt.Errorf("i2pd exited before its SAM port opened")
			}
		}
	}
}

func stopUnwaitedCommand(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	_ = terminateProcess(cmd.Process)
	waited := make(chan struct{})
	go func() { _ = cmd.Wait(); close(waited) }()
	select {
	case <-waited:
	case <-time.After(10 * time.Second):
		_ = cmd.Process.Kill()
		<-waited
	}
}

func startSAMEepsite(ctx context.Context, cfg I2PConfig, samAddress string, paths Paths, listener net.Listener, provider string, cmd *exec.Cmd) (*I2PService, error) {
	if err := ensurePrivateDir(filepath.Join(paths.Data, "i2p", "site")); err != nil {
		return nil, err
	}
	keyPath := filepath.Join(paths.Data, "i2p", "site", "site-keys.dat")
	priv, err := loadOrCreateI2PKey(ctx, samAddress, keyPath, cfg.SignatureType)
	if err != nil {
		return nil, err
	}
	control, reader, err := samDial(ctx, samAddress)
	if err != nil {
		return nil, err
	}
	baseID := fmt.Sprintf("site-%d", os.Getpid())
	id := baseID
	for attempt := 0; attempt < 2; attempt++ {
		cmdline := fmt.Sprintf("SESSION CREATE STYLE=STREAM ID=%s DESTINATION=%s i2cp.leaseSetEncType=4 inbound.length=%d outbound.length=%d inbound.quantity=%d outbound.quantity=%d", id, priv, cfg.InboundLength, cfg.OutboundLength, cfg.InboundQuantity, cfg.OutboundQuantity)
		reply, e := samCommandTimeout(control, reader, time.Duration(cfg.BootstrapTimeout)*time.Second, cmdline)
		if e != nil {
			_ = control.Close()
			return nil, e
		}
		if reply.values["RESULT"] == "OK" {
			break
		}
		if reply.values["RESULT"] == "DUPLICATED_ID" && attempt == 0 {
			id = baseID + "-retry"
			continue
		}
		_ = control.Close()
		return nil, fmt.Errorf("SAM session create failed: %s %s", reply.values["RESULT"], reply.values["MESSAGE"])
	}
	forward, forwardReader, err := samDial(ctx, samAddress)
	if err != nil {
		_ = control.Close()
		return nil, err
	}
	port := listener.Addr().(*net.TCPAddr).Port
	reply, err := samCommand(forward, forwardReader, fmt.Sprintf("STREAM FORWARD ID=%s PORT=%d HOST=127.0.0.1 SILENT=true", id, port))
	if err != nil || reply.values["RESULT"] != "OK" {
		_ = forward.Close()
		_ = control.Close()
		if err == nil {
			err = fmt.Errorf("SAM STREAM FORWARD failed: %s", reply.values["RESULT"])
		}
		return nil, err
	}
	address, err := i2pAddress(priv)
	if err != nil {
		_ = forward.Close()
		_ = control.Close()
		return nil, err
	}
	svc := &I2PService{control: control, forward: forward, listener: listener, backendPort: port, provider: provider, address: address, cmd: cmd, controlGone: make(chan struct{}), forwardGone: make(chan struct{})}
	go func() { _, _ = io.Copy(io.Discard, control); close(svc.controlGone) }()
	go func() { _, _ = io.Copy(io.Discard, forward); close(svc.forwardGone) }()
	if cmd != nil {
		svc.exited = make(chan error, 1)
		go func() { svc.exited <- cmd.Wait(); close(svc.exited) }()
	}
	return svc, nil
}

func loadOrCreateI2PKey(ctx context.Context, address, path string, sigType int) (string, error) {
	if b, err := os.ReadFile(path); err == nil {
		line := strings.TrimSpace(string(b))
		if len(line) > 100 {
			if _, e := decodeI2PBase64(line); e == nil {
				return line, nil
			}
		}
		return "", fmt.Errorf("persisted I2P destination key is invalid")
	}
	c, reader, err := samDial(ctx, address)
	if err != nil {
		return "", err
	}
	reply, err := samCommand(c, reader, fmt.Sprintf("DEST GENERATE SIGNATURE_TYPE=%d", sigType))
	_ = c.Close()
	if err != nil {
		return "", err
	}
	if reply.values["PRIV"] == "" {
		return "", fmt.Errorf("SAM destination generation failed: %s", reply.values["RESULT"])
	}
	priv := reply.values["PRIV"]
	if _, err := decodeI2PBase64(priv); err != nil {
		return "", fmt.Errorf("SAM returned invalid destination key")
	}
	if err := ensurePrivateFile(path, []byte(priv+"\n")); err != nil {
		return "", err
	}
	return priv, nil
}

func decodeI2PBase64(value string) ([]byte, error) {
	return base64.NewEncoding(i2pBase64).DecodeString(value)
}
func i2pAddress(priv string) (string, error) {
	raw, err := decodeI2PBase64(priv)
	if err != nil {
		return "", err
	}
	if len(raw) < 387 {
		return "", fmt.Errorf("I2P destination key is too short")
	}
	certLen := int(raw[385])<<8 | int(raw[386])
	length := 387 + certLen
	if length > len(raw) {
		return "", fmt.Errorf("I2P destination certificate is truncated")
	}
	sum := sha256.Sum256(raw[:length])
	return strings.ToLower(base32NoPadding(sum[:])) + ".b32.i2p", nil
}
func base32NoPadding(b []byte) string { return strings.TrimRight(base32Encoder.EncodeToString(b), "=") }

func (m *I2PManager) monitor(s *I2PService) bool {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	failures := 0
	for {
		select {
		case <-m.ctx.Done():
			_ = s.Close()
			return false
		case <-s.controlGone:
			log.Printf("WARN: I2P SAM session control connection closed")
			return true
		case <-s.forwardGone:
			log.Printf("WARN: I2P STREAM FORWARD connection closed")
			return true
		case err, ok := <-s.exited:
			if s.cmd != nil && !ok || err != nil {
				log.Printf("WARN: managed i2pd exited; restarting")
				return true
			}
		case <-ticker.C:
			if s.cmd != nil {
				if !processMatches(s.cmd.Process.Pid, s.cmd.Path) {
					return true
				}
			} else if !samReachable(m.ctx, samAddressOf(m.cfg)) {
				failures++
				if failures >= 3 {
					return true
				}
			} else {
				failures = 0
			}
		}
	}
}
func samAddressOf(cfg I2PConfig) string { return sanitizeSAMAddress(cfg.SAMAddress) }
func (m *I2PManager) clearService(s *I2PService) {
	_ = s.Close()
	m.mu.Lock()
	if m.service == s {
		m.service = nil
	}
	m.mu.Unlock()
}
func (s *I2PService) Close() error {
	if s.forward != nil {
		_ = s.forward.Close()
	}
	if s.control != nil {
		_ = s.control.Close()
	}
	if s.cmd != nil && s.cmd.Process != nil {
		_ = terminateProcess(s.cmd.Process)
		select {
		case <-s.exited:
		case <-time.After(10 * time.Second):
			_ = s.cmd.Process.Kill()
			<-s.exited
		}
	}
	if s.listener != nil {
		return s.listener.Close()
	}
	return nil
}

var base32Encoder = base32.StdEncoding.WithPadding(base32.NoPadding)
