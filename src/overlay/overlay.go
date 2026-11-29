// Package overlay manages the server-owned Tor and I2P provider processes.
//
// Managers are started with a context, resolved application directories, and a
// callback that serves each dedicated loopback listener. Tor listeners require
// a PROXY v1 header; I2P listeners carry plain HTTP. Call Close before shutting
// down the clearnet server so provider processes and listeners stop cleanly.
package overlay

import (
	"context"
	"errors"
	"net"
	"net/http"
	"sync"
	"time"
)

// Paths contains the already-resolved application directories. Overlay data is
// always stored beneath these directories and never in system Tor/I2P paths.
type Paths struct {
	Config string
	Data   string
	Logs   string
}

// ServeFunc starts the HTTP server on a provider-specific listener. It is
// called before a provider is asked to forward traffic to that listener.
type ServeFunc func(net.Listener)

// State is a lifecycle state visible to health and status endpoints.
type State string

const (
	StateDisabled   State = "disabled"
	StateNoProvider State = "no_provider"
	StateStarting   State = "starting"
	StateBuilding   State = "building"
	StateRunning    State = "running"
	StateError      State = "error"
)

// TorStatus reports the managed Tor hidden-service state without exposing
// control-port details or secret key material.
type TorStatus struct {
	Enabled            bool
	State              State
	Running            bool
	PID                int
	Version            string
	OnionAddress       string
	BackendPort        int
	BootstrapPercent   int
	CircuitEstablished bool
	LastError          string
	UpdatedAt          time.Time
}

// I2PStatus reports the managed eepsite state. State is the lifecycle value;
// Status is the client-facing normalized value required by the health API.
type I2PStatus struct {
	Enabled     bool
	Running     bool
	Provider    string
	PID         int
	State       State
	Status      string
	Address     string
	BackendPort int
	LastError   string
	UpdatedAt   time.Time
}

// ErrI2PDisabled indicates that I2P was intentionally disabled and no provider
// lookup, directory creation, listener allocation, or SAM request was made.
var ErrI2PDisabled = errors.New("i2p disabled")

// TorManager owns one isolated Tor process and its hidden-service listener.
// Start returns immediately; bootstrap happens in the background.
type TorManager struct {
	mu        sync.RWMutex
	ctx       context.Context
	cancel    context.CancelFunc
	cfg       TorConfig
	paths     Paths
	serve     ServeFunc
	service   *TorService
	status    TorStatus
	done      chan struct{}
	started   bool
	closeOnce sync.Once
}

// I2PManager owns the I2P SAM session and, when using Model A, a dedicated
// i2pd process. Start returns immediately; tunnel building happens in the
// background.
type I2PManager struct {
	mu        sync.RWMutex
	ctx       context.Context
	cancel    context.CancelFunc
	cfg       I2PConfig
	paths     Paths
	serve     ServeFunc
	service   *I2PService
	status    I2PStatus
	done      chan struct{}
	started   bool
	closeOnce sync.Once
}

// NewTorManager creates a Tor manager. Tor is auto-enabled only when the
// configured or discovered binary is available.
func NewTorManager(ctx context.Context, cfg TorConfig, paths Paths, serve ServeFunc) *TorManager {
	if ctx == nil {
		ctx = context.Background()
	}
	managerCtx, cancel := context.WithCancel(ctx)
	return &TorManager{ctx: managerCtx, cancel: cancel, cfg: cfg, paths: paths, serve: serve, done: make(chan struct{}), status: TorStatus{State: StateDisabled}}
}

// NewI2PManager creates an I2P manager with the caller's computed enabled
// default. Outside containers that default is false; inside application
// containers it is true unless explicitly overridden.
func NewI2PManager(ctx context.Context, cfg I2PConfig, paths Paths, serve ServeFunc) *I2PManager {
	if ctx == nil {
		ctx = context.Background()
	}
	managerCtx, cancel := context.WithCancel(ctx)
	state := StateDisabled
	if cfg.Enabled {
		state = StateStarting
	}
	status := "disabled"
	if cfg.Enabled {
		status = "starting"
	}
	return &I2PManager{ctx: managerCtx, cancel: cancel, cfg: cfg, paths: paths, serve: serve, done: make(chan struct{}), status: I2PStatus{Enabled: cfg.Enabled, State: state, Status: status, Provider: "none"}}
}

// Start begins Tor discovery and startup without delaying the clearnet server.
// An absent Tor binary is a normal disabled state, not a server error.
func (m *TorManager) Start() error {
	m.mu.Lock()
	if m.ctx.Err() != nil {
		m.mu.Unlock()
		return m.ctx.Err()
	}
	if m.started {
		m.mu.Unlock()
		return nil
	}
	m.started = true
	m.mu.Unlock()
	go m.run()
	return nil
}

// Start begins I2P provider discovery and startup without delaying the
// clearnet server. Disabled I2P is a silent no-op.
func (m *I2PManager) Start() error {
	m.mu.Lock()
	if m.ctx.Err() != nil {
		m.mu.Unlock()
		return m.ctx.Err()
	}
	if m.started {
		m.mu.Unlock()
		return nil
	}
	m.started = true
	m.mu.Unlock()
	go m.run()
	return nil
}

// Status returns a snapshot of Tor's current state.
func (m *TorManager) Status() TorStatus {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.status
}

// Status returns a snapshot of I2P's current state.
func (m *I2PManager) Status() I2PStatus {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.status
}

// OnionAddress returns the active hidden-service address, if available.
func (m *TorManager) OnionAddress() string { return m.Status().OnionAddress }

// EepsiteAddress returns the active I2P address, if available.
func (m *I2PManager) EepsiteAddress() string { return m.Status().Address }

// GetHTTPClient returns a direct or Tor-routed client. Tor routing is only
// available when server.tor.use_network is enabled and the managed SocksPort
// became available.
func (m *TorManager) GetHTTPClient(useTor bool) *http.Client {
	m.mu.RLock()
	service := m.service
	m.mu.RUnlock()
	if service != nil {
		return service.GetHTTPClient(useTor)
	}
	return &http.Client{Timeout: 30 * time.Second}
}

// Close stops the managed Tor process and backend listener, then waits for the
// background lifecycle monitor to exit.
func (m *TorManager) Close() error {
	m.closeOnce.Do(func() {
		m.mu.Lock()
		started := m.started
		m.cancel()
		if !started {
			close(m.done)
		}
		m.mu.Unlock()
	})
	<-m.done
	return nil
}

// Close shuts down the SAM session and managed i2pd process, then waits for the
// background lifecycle monitor to exit.
func (m *I2PManager) Close() error {
	m.closeOnce.Do(func() {
		m.mu.Lock()
		started := m.started
		m.cancel()
		if !started {
			close(m.done)
		}
		m.mu.Unlock()
	})
	<-m.done
	return nil
}

func (m *TorManager) setStatus(status TorStatus) {
	status.UpdatedAt = time.Now().UTC()
	m.mu.Lock()
	m.status = status
	m.mu.Unlock()
}

func (m *I2PManager) setStatus(status I2PStatus) {
	status.UpdatedAt = time.Now().UTC()
	if status.State == StateRunning {
		status.Status = "healthy"
	} else if status.State == StateError || status.State == StateNoProvider {
		status.Status = "unavailable"
	} else if status.State == StateBuilding || status.State == StateStarting {
		status.Status = "starting"
	} else {
		status.Status = "disabled"
	}
	m.mu.Lock()
	m.status = status
	m.mu.Unlock()
}
