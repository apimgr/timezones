package main

import (
	"encoding/json"
	"io"
	"os"
	"strings"
	"testing"
	"time"
)

func TestPrintDataFormats(t *testing.T) {
	data := json.RawMessage(`[{"value":"Eastern Standard Time","abbr":"EST","offset":-5,"isdst":false,"text":"Eastern time","utc":["America/New_York"]}]`)
	for _, test := range []struct{ format, contains string }{
		{"json", `"America/New_York"`}, {"plain", "UTC-5.00"}, {"table", "Eastern Standard Time"},
	} {
		t.Run(test.format, func(t *testing.T) {
			got, err := captureClientOutput(func() error { return printData(data, test.format, false, "en", "dark") })
			if err != nil || !strings.Contains(got, test.contains) {
				t.Fatalf("%s output = %q, %v", test.format, got, err)
			}
		})
	}
	for _, format := range []string{"unknown", "yaml", "csv"} {
		if _, err := captureClientOutput(func() error { return printData(data, format, false, "en", "dark") }); err == nil {
			t.Errorf("unsupported format %q accepted", format)
		}
	}
	if _, err := captureClientOutput(func() error { return printData(json.RawMessage("{"), "json", false, "en", "dark") }); err == nil {
		t.Fatal("invalid JSON accepted")
	}
}

func TestWriteRequestDetails(t *testing.T) {
	var output strings.Builder
	writeRequestDetails(&output, requestDetails{server: "https://time.example", requestID: "req_123", elapsed: 12 * time.Millisecond})
	for _, value := range []string{"Server: https://time.example", "Request ID: req_123", "Elapsed: 12ms"} {
		if !strings.Contains(output.String(), value) {
			t.Errorf("request details %q missing from %q", value, output.String())
		}
	}
}

func TestPrintFallbacksAndColorChoices(t *testing.T) {
	for _, value := range []struct{ raw, want string }{
		{`{"z":2,"a":1}`, "a: 1"}, {`42`, "42"}, {`null`, ""}, {`not-json`, ""},
	} {
		got, err := captureClientOutput(func() error { return printPlain(json.RawMessage(value.raw)) })
		if value.raw == "not-json" {
			if err == nil {
				t.Fatal("invalid plain data accepted")
			}
			continue
		}
		if err != nil || !strings.Contains(got, value.want) {
			t.Fatalf("plain output for %s = %q, %v", value.raw, got, err)
		}
	}
	if !colorEnabledFor("yes", true, true, false, "xterm") || !colorEnabledFor("on", true, true, false, "dumb") || colorEnabledFor("on", true, true, true, "xterm") || colorEnabledFor("on", true, false, false, "xterm") || colorEnabledFor("no", true, true, false, "xterm") {
		t.Fatal("explicit color choices are incorrect")
	}
	if colorEnabledFor("auto", false, true, true, "xterm") {
		t.Fatal("auto color ignored NO_COLOR")
	}
	if colorEnabledFor("auto", false, true, false, "dumb") {
		t.Fatal("auto color enabled for dumb terminal")
	}
	if !colorEnabledFor("true", false, true, false, "xterm") || colorEnabledFor("false", false, true, false, "xterm") {
		t.Fatal("truthy and falsey color settings were not parsed")
	}
}

func TestShouldUsePagerModes(t *testing.T) {
	tests := []struct {
		name     string
		mode     string
		output   []byte
		terminal bool
		height   int
		want     bool
		wantErr  bool
	}{
		{name: "auto below terminal height", mode: "auto", output: []byte("a\nb\n"), terminal: true, height: 4},
		{name: "auto at terminal height", mode: "auto", output: []byte("a\nb\nc\nd\n"), terminal: true, height: 4, want: true},
		{name: "auto without terminal", mode: "auto", output: []byte("a\nb\nc\nd\n"), height: 4},
		{name: "always with terminal", mode: "always", terminal: true, height: 24, want: true},
		{name: "always without terminal", mode: "always", height: 24},
		{name: "never", mode: "never", terminal: true, height: 2},
		{name: "invalid mode", mode: "sometimes", wantErr: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := shouldUsePager(test.mode, test.output, test.terminal, test.height)
			if (err != nil) != test.wantErr || got != test.want {
				t.Fatalf("shouldUsePager() = (%t, %v), want (%t, error=%t)", got, err, test.want, test.wantErr)
			}
		})
	}
}

func captureClientOutput(call func() error) (string, error) {
	previous := os.Stdout
	reader, writer, err := os.Pipe()
	if err != nil {
		return "", err
	}
	os.Stdout = writer
	callErr := call()
	_ = writer.Close()
	os.Stdout = previous
	content, readErr := io.ReadAll(reader)
	_ = reader.Close()
	if callErr != nil {
		return string(content), callErr
	}
	return string(content), readErr
}
