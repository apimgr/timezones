package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

type apiClient struct {
	baseURL     string
	version     string
	token       string
	client      *http.Client
	retries     int
	delay       time.Duration
	cache       responseCache
	language    string
	lastRequest requestDetails
}

type requestDetails struct {
	server    string
	requestID string
	elapsed   time.Duration
}

type apiEnvelope struct {
	OK         bool            `json:"ok"`
	Data       json.RawMessage `json:"data"`
	Error      string          `json:"error"`
	Message    string          `json:"message"`
	Pagination json.RawMessage `json:"pagination,omitempty"`
}

func newAPIClient(baseURL, version, token string, timeout time.Duration, retries int, delay time.Duration) *apiClient {
	if retries < 0 {
		retries = 0
	}
	if retries > 10 {
		retries = 10
	}
	return &apiClient{
		baseURL:  strings.TrimRight(baseURL, "/"),
		version:  version,
		token:    token,
		client:   &http.Client{Timeout: timeout},
		retries:  retries,
		delay:    delay,
		language: "en",
	}
}

func (c *apiClient) get(ctx context.Context, path string, query url.Values) (json.RawMessage, int, error) {
	return c.request(ctx, http.MethodGet, path, query, nil)
}

func (c *apiClient) request(ctx context.Context, method, path string, query url.Values, payload any) (json.RawMessage, int, error) {
	started := time.Now()
	u, err := url.Parse(c.baseURL)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return nil, 0, fmt.Errorf("%s", cliText(c.language, "invalid_server"))
	}
	escapedPath := strings.TrimRight(u.EscapedPath(), "/") + "/api/" + url.PathEscape(c.version) + path
	decodedPath, err := url.PathUnescape(escapedPath)
	if err != nil {
		return nil, 0, fmt.Errorf("%s", cliText(c.language, "invalid_response"))
	}
	u.Path = decodedPath
	u.RawPath = escapedPath
	u.RawQuery = query.Encode()
	cacheKey := u.String()
	cacheable := method == http.MethodGet && c.token == "" && !strings.Contains(path, "/server/preferences/tokens") &&
		path != "/timezones/random" && !strings.HasPrefix(path, "/timezones/current/")
	if cacheable {
		if cached, ok := c.cache.read(cacheKey); ok {
			c.lastRequest = requestDetails{server: c.baseURL, elapsed: time.Since(started)}
			return cached, 0, nil
		}
	}
	var requestBody []byte
	if payload != nil {
		requestBody, err = json.Marshal(payload)
		if err != nil {
			return nil, 0, fmt.Errorf("encode request: %w", err)
		}
	}
	var response *http.Response
	for attempt := 0; attempt <= c.retries; attempt++ {
		request, requestErr := http.NewRequestWithContext(ctx, method, u.String(), bytes.NewReader(requestBody))
		if requestErr != nil {
			return nil, 0, requestErr
		}
		request.Header.Set("Accept", "application/json")
		request.Header.Set("Accept-Language", c.language)
		request.Header.Set("User-Agent", fmt.Sprintf("timezones-cli/%s", Version))
		if payload != nil {
			request.Header.Set("Content-Type", "application/json")
		}
		if c.token != "" {
			request.Header.Set("Authorization", "Bearer "+c.token)
		}
		response, err = c.client.Do(request)
		if err == nil && (response.StatusCode < http.StatusInternalServerError || method != http.MethodGet) {
			break
		}
		if response != nil {
			_ = response.Body.Close()
			response = nil
		}
		if attempt == c.retries || method != http.MethodGet {
			if err != nil {
				return nil, 69, fmt.Errorf("%s", cliTextFormat(c.language, "connection_error", map[string]string{"server": c.baseURL, "error": err.Error()}))
			}
			return nil, 1, fmt.Errorf("%s", cliText(c.language, "temporary_failure"))
		}
		wait := c.delay * time.Duration(attempt+1)
		if wait > 5*time.Second {
			wait = 5 * time.Second
		}
		select {
		case <-ctx.Done():
			return nil, 69, ctx.Err()
		case <-time.After(wait):
		}
	}
	defer response.Body.Close()
	c.lastRequest = requestDetails{
		server:    c.baseURL,
		requestID: response.Header.Get("X-Request-ID"),
		elapsed:   time.Since(started),
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, 16<<20))
	if err != nil {
		return nil, 1, err
	}
	var envelope apiEnvelope
	if err := json.Unmarshal(body, &envelope); err != nil {
		return nil, 1, fmt.Errorf("%s", cliText(c.language, "invalid_response"))
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 || !envelope.OK {
		message := envelope.Message
		if message == "" {
			message = http.StatusText(response.StatusCode)
		}
		code := 1
		switch response.StatusCode {
		case http.StatusUnauthorized, http.StatusForbidden:
			code = 77
		case http.StatusNotFound:
			code = 66
		case http.StatusBadRequest:
			code = 65
		}
		return nil, code, fmt.Errorf("%s", message)
	}
	if cacheable && responseCacheable(response.Header.Get("Cache-Control")) {
		c.cache.write(cacheKey, envelope.Data)
	}
	return envelope.Data, 0, nil
}

func responseCacheable(value string) bool {
	for _, directive := range strings.Split(strings.ToLower(value), ",") {
		switch strings.TrimSpace(strings.SplitN(directive, "=", 2)[0]) {
		case "private", "no-store", "no-cache", "must-revalidate":
			return false
		}
	}
	return true
}
