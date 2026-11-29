package main

import (
	"strconv"
	"time"
)

// Build metadata is set through linker flags; BuildDate derives from BuildEpoch.
var (
	Version      = "devel"
	CommitID     = "N/A"
	BuildDate    = "N/A"
	BuildEpoch   = "0"
	OfficialSite = ""
)

// buildEpoch parses the captured Unix build timestamp, returning zero when unset or invalid.
func buildEpoch() int64 {
	epoch, err := strconv.ParseInt(BuildEpoch, 10, 64)
	if err != nil {
		return 0
	}
	return epoch
}

// init derives the RFC 3339 UTC build date from the embedded build epoch.
func init() {
	if epoch := buildEpoch(); epoch > 0 {
		BuildDate = time.Unix(epoch, 0).UTC().Format("2006-01-02T15:04:05Z")
	}
}
