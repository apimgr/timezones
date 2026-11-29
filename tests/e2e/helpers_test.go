//go:build e2e

package e2e

import "os"

func baseURL() string {
	if value := os.Getenv("E2E_BASE_URL"); value != "" {
		return value
	}
	return "http://127.0.0.1:64580"
}

func cdpURL() string {
	if value := os.Getenv("E2E_CDP_ENDPOINT"); value != "" {
		return value
	}
	return "http://127.0.0.1:9222"
}
