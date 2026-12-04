package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/apimgr/timezones/src/common/theme"
	"github.com/apimgr/timezones/src/config"
	"github.com/apimgr/timezones/src/timezones"
	"golang.org/x/term"
)

func printData(raw json.RawMessage, format string, color bool, lang, themeMode string) error {
	return printDataWithPager(raw, format, color, lang, themeMode, "never")
}

func writeRequestDetails(output io.Writer, details requestDetails) {
	requestID := details.requestID
	if requestID == "" {
		requestID = "not provided"
	}
	fmt.Fprintf(output, "Server: %s\nRequest ID: %s\nElapsed: %s\n", details.server, requestID, details.elapsed.Round(time.Millisecond))
}

func printDataWithPager(raw json.RawMessage, format string, color bool, lang, themeMode, pager string) error {
	if pager == "" {
		pager = "auto"
	}
	var output bytes.Buffer
	if err := writeData(&output, raw, format, color, lang, themeMode); err != nil {
		return err
	}
	return outputWithPager(output.Bytes(), pager)
}

func writeData(output io.Writer, raw json.RawMessage, format string, color bool, lang, themeMode string) error {
	switch format {
	case "json":
		var value any
		if err := json.Unmarshal(raw, &value); err != nil {
			return err
		}
		encoder := json.NewEncoder(output)
		encoder.SetIndent("", "  ")
		return encoder.Encode(value)
	case "plain":
		return printPlainTo(output, raw)
	case "table":
		return printTableTo(output, raw, color, lang, themeMode)
	default:
		return fmt.Errorf("%s", cliTextFormat(lang, "output_format_error", map[string]string{"format": format}))
	}
}

func printPlain(raw json.RawMessage) error {
	return printPlainTo(os.Stdout, raw)
}

func printPlainTo(output io.Writer, raw json.RawMessage) error {
	var records []timezones.Timezone
	if err := json.Unmarshal(raw, &records); err == nil {
		for _, zone := range records {
			fmt.Fprintf(output, "%s (%s) UTC%+.2f — %s\n", zone.Value, zone.Abbr, zone.Offset, zone.Text)
		}
		return nil
	}
	var zone timezones.Timezone
	if err := json.Unmarshal(raw, &zone); err == nil && zone.Value != "" {
		fmt.Fprintf(output, "%s (%s) UTC%+.2f — %s\n", zone.Value, zone.Abbr, zone.Offset, zone.Text)
		fmt.Fprintf(output, "IANA: %s\n", strings.Join(zone.UTC, ", "))
		return nil
	}
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		return err
	}
	if object, ok := value.(map[string]any); ok {
		keys := make([]string, 0, len(object))
		for key := range object {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			fmt.Fprintf(output, "%s: %v\n", key, object[key])
		}
		return nil
	}
	fmt.Fprintf(output, "%v\n", value)
	return nil
}

func printTableTo(output io.Writer, raw json.RawMessage, color bool, lang, themeMode string) error {
	var records []timezones.Timezone
	if err := json.Unmarshal(raw, &records); err == nil {
		writer := tabwriter.NewWriter(output, 0, 4, 2, ' ', 0)
		header := strings.Join([]string{cliText(lang, "table_name"), cliText(lang, "table_abbr"), cliText(lang, "table_offset"), cliText(lang, "table_dst"), cliText(lang, "table_ids")}, "\t")
		if color {
			palette := theme.GetTerminalPalette(themeMode)
			header = fmt.Sprintf("\x1b[1;38;5;%sm%s\x1b[0m", palette.Primary, header)
		}
		fmt.Fprintln(writer, header)
		for _, zone := range records {
			fmt.Fprintf(writer, "%s\t%s\t%+.2f\t%t\t%s\n", zone.Value, zone.Abbr, zone.Offset, zone.IsDST, strings.Join(zone.UTC, ", "))
		}
		return writer.Flush()
	}
	var object map[string]any
	if err := json.Unmarshal(raw, &object); err == nil && len(object) > 0 {
		writer := tabwriter.NewWriter(output, 0, 4, 2, ' ', 0)
		keys := make([]string, 0, len(object))
		for key := range object {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			fmt.Fprintf(writer, "%s\t%v\n", key, object[key])
		}
		return writer.Flush()
	}
	return printPlainTo(output, raw)
}

func shouldUsePager(mode string, output []byte, terminal bool, height int) (bool, error) {
	switch mode {
	case "never":
		return false, nil
	case "always":
		return terminal, nil
	case "auto":
		if !terminal {
			return false, nil
		}
		if height < 2 {
			height = 24
		}
		return bytes.Count(output, []byte{'\n'}) >= height, nil
	default:
		return false, fmt.Errorf("output.pager must be auto, always, or never")
	}
}

func outputWithPager(output []byte, mode string) error {
	height := 24
	terminal := term.IsTerminal(int(os.Stdout.Fd()))
	if terminal {
		if _, detectedHeight, err := term.GetSize(int(os.Stdout.Fd())); err == nil {
			height = detectedHeight
		}
	}
	usePager, err := shouldUsePager(mode, output, terminal, height)
	if err != nil {
		return err
	}
	if !usePager {
		_, err = os.Stdout.Write(output)
		return err
	}
	pager, err := exec.LookPath("less")
	args := []string{"-R"}
	if err != nil {
		pager, err = exec.LookPath("more")
		args = nil
	}
	if err != nil {
		_, writeErr := os.Stdout.Write(output)
		return writeErr
	}
	command := exec.Command(pager, args...)
	command.Stdin = bytes.NewReader(output)
	command.Stdout = os.Stdout
	command.Stderr = os.Stderr
	if err := command.Run(); err != nil {
		return fmt.Errorf("run output pager: %w", err)
	}
	return nil
}

func colorEnabled(value string, explicitCLI ...bool) bool {
	explicit := len(explicitCLI) > 0 && explicitCLI[0]
	return colorEnabledFor(value, explicit, term.IsTerminal(int(os.Stdout.Fd())), os.Getenv("NO_COLOR") != "", os.Getenv("TERM"))
}

func colorEnabledFor(value string, explicitCLI, stdoutIsTTY, noColor bool, terminal string) bool {
	if !stdoutIsTTY || noColor {
		return false
	}
	if explicitCLI {
		parsed, err := config.ParseBool(value, false)
		return err == nil && parsed
	}
	if terminal == "dumb" {
		return false
	}
	if value == "" || strings.EqualFold(value, "auto") {
		return true
	}
	parsed, err := config.ParseBool(value, false)
	return err == nil && parsed
}
