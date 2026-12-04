package app

import (
	"context"
	"errors"
	"net"
	"net/http"

	"github.com/apimgr/timezones/src/blocklist"
	"github.com/apimgr/timezones/src/geoip"
)

var (
	Version       = "devel"
	CommitID      = "N/A"
	BuildDate     = "N/A"
	BuildEpoch    = "0"
	OfficialSite  = ""
	timezonesJSON []byte
)

// BuildInfo contains linker-provided metadata passed from the process entry.
type BuildInfo struct {
	Version      string
	CommitID     string
	BuildDate    string
	BuildEpoch   string
	OfficialSite string
}

// Config contains process options and injected resources for one application run.
type Config struct {
	Build           BuildInfo
	TimezoneData    []byte
	Port            string
	Address         string
	ConfigDir       string
	DataDir         string
	CacheDir        string
	LogsDir         string
	BackupDir       string
	PIDFile         string
	BaseURL         string
	Mode            string
	Debug           bool
	DebugSet        bool
	DebugEnabled    bool
	Daemon          bool
	DaemonSet       bool
	Color           string
	Language        string
	Shell           string
	UpdateCommand   string
	Service         string
	Maintenance     string
	Args            []string
	ShowHelp        bool
	ShowVersion     bool
	ShowStatus      bool
	ShowConfig      bool
	I2P             string
	TokenDisclosure func(string)
	GeoIPUpdater    *geoip.Updater
	BlocklistClient *http.Client
	BlocklistConfig *blocklist.Config
	Listener        net.Listener
	Ready           chan<- struct{}
}

// Run starts the application with the supplied context and configuration.
func Run(ctx context.Context, cfg Config) error {
	for {
		err := run(ctx, cfg)
		if !errors.Is(err, errDatabaseRecovered) {
			return err
		}
		cfg.Listener = nil
		cfg.Ready = nil
	}
}
