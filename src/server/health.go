package server

import (
	"bytes"
	"encoding/json"
	"sort"
	"strconv"
	"strings"
	"time"
)

type orderedHealthFeatures map[string]any
type orderedHealthChecks struct {
	values map[string]string
	order  []string
}

func (features orderedHealthFeatures) MarshalJSON() ([]byte, error) {
	return marshalOrderedHealthMap(map[string]any(features), []string{"tor", "i2p", "geoip", "blocklists"})
}

func (checks orderedHealthChecks) MarshalJSON() ([]byte, error) {
	values := make(map[string]any, len(checks.values))
	for key, value := range checks.values {
		values[key] = value
	}
	return marshalOrderedHealthMap(values, checks.order)
}

func newOrderedHealthChecks(values map[string]string, order []string) orderedHealthChecks {
	return orderedHealthChecks{values: values, order: append([]string(nil), order...)}
}

func marshalOrderedHealthMap(values map[string]any, preferred []string) ([]byte, error) {
	keys := make([]string, 0, len(values))
	seen := make(map[string]bool, len(values))
	for _, key := range preferred {
		if _, exists := values[key]; exists {
			keys = append(keys, key)
			seen[key] = true
		}
	}
	remainder := make([]string, 0, len(values)-len(keys))
	for key := range values {
		if !seen[key] {
			remainder = append(remainder, key)
		}
	}
	sort.Strings(remainder)
	keys = append(keys, remainder...)
	var output bytes.Buffer
	output.WriteByte('{')
	for index, key := range keys {
		if index > 0 {
			output.WriteByte(',')
		}
		encodedKey, err := json.Marshal(key)
		if err != nil {
			return nil, err
		}
		encodedValue, err := json.Marshal(values[key])
		if err != nil {
			return nil, err
		}
		output.Write(encodedKey)
		output.WriteByte(':')
		output.Write(encodedValue)
	}
	output.WriteByte('}')
	return output.Bytes(), nil
}

type healthResponse struct {
	Project         projectInfo           `json:"project"`
	Status          string                `json:"status"`
	PendingRestart  bool                  `json:"pending_restart,omitempty"`
	RestartReason   []string              `json:"restart_reason,omitempty"`
	DegradedReasons []string              `json:"degraded_reasons,omitempty"`
	Maintenance     *maintenanceInfo      `json:"maintenance,omitempty"`
	Version         string                `json:"version"`
	GoVersion       string                `json:"go_version"`
	Build           buildInfo             `json:"build"`
	Uptime          string                `json:"uptime"`
	Mode            string                `json:"mode"`
	Timestamp       time.Time             `json:"timestamp"`
	Features        orderedHealthFeatures `json:"features"`
	Checks          orderedHealthChecks   `json:"checks"`
	Stats           statsInfo             `json:"stats"`
}

type projectInfo struct {
	Name        string `json:"name"`
	Tagline     string `json:"tagline"`
	Description string `json:"description"`
}

type buildInfo struct {
	Commit string `json:"commit"`
	Date   string `json:"date"`
}

type maintenanceInfo struct {
	Reason      string          `json:"reason"`
	Message     string          `json:"message"`
	Since       string          `json:"since"`
	SelfHealing selfHealingInfo `json:"self_healing"`
}

type selfHealingInfo struct {
	Enabled     bool    `json:"enabled"`
	Exhausted   bool    `json:"exhausted"`
	Attempts    int     `json:"attempts"`
	LastAttempt *string `json:"last_attempt"`
	NextAttempt *string `json:"next_attempt"`
}

type statsInfo struct {
	RequestsTotal     int64 `json:"requests_total"`
	Requests24h       int64 `json:"requests_24h"`
	ActiveConnections int64 `json:"active_connections"`
}

func formatHealthUptime(startedAt, now time.Time) string {
	if startedAt.IsZero() || now.Before(startedAt) {
		return "0s"
	}
	remaining := now.Sub(startedAt).Round(time.Second)
	if remaining < time.Minute {
		return remaining.String()
	}
	days := int(remaining / (24 * time.Hour))
	remaining %= 24 * time.Hour
	hours := int(remaining / time.Hour)
	remaining %= time.Hour
	minutes := int(remaining / time.Minute)
	parts := make([]string, 0, 3)
	if days > 0 {
		parts = append(parts, formatHealthUnit(days, "d"))
	}
	if hours > 0 {
		parts = append(parts, formatHealthUnit(hours, "h"))
	}
	if minutes > 0 || len(parts) == 0 {
		parts = append(parts, formatHealthUnit(minutes, "m"))
	}
	return strings.Join(parts, " ")
}

func formatHealthUnit(value int, unit string) string {
	return strconv.Itoa(value) + unit
}
