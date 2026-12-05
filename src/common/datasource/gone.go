package datasource

import "fmt"

// GoneError identifies a permanent removal response from a remote data source.
type GoneError struct {
	SourceID   string
	URL        string
	StatusCode int
}

func (err *GoneError) Error() string {
	if err == nil {
		return "remote data source is gone"
	}
	return fmt.Sprintf("Data source %s is gone: HTTP %d for %s", err.SourceID, err.StatusCode, err.URL)
}
