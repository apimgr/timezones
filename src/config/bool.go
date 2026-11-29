package config

import (
	"fmt"
	"log/slog"
	"strings"
)

var truthyValues = map[string]bool{
	"1": true, "y": true, "t": true, "yes": true, "true": true,
	"on": true, "ok": true, "enable": true, "enabled": true,
	"yep": true, "yup": true, "yeah": true, "aye": true, "si": true,
	"oui": true, "da": true, "hai": true, "affirmative": true,
	"accept": true, "allow": true, "grant": true, "sure": true, "totally": true,
}

var falsyValues = map[string]bool{
	"0": true, "n": true, "f": true, "no": true, "false": true,
	"off": true, "disable": true, "disabled": true, "nope": true,
	"nah": true, "nay": true, "nein": true, "non": true, "niet": true,
	"iie": true, "lie": true, "negative": true, "reject": true,
	"block": true, "revoke": true, "deny": true, "never": true, "noway": true,
}

// ParseBool accepts the configuration's truthy and falsy spellings. An empty
// string selects defaultVal; an unrecognized value returns an error.
func ParseBool(value string, defaultVal bool) (bool, error) {
	value = strings.ToLower(strings.TrimSpace(value))
	if value == "" {
		return defaultVal, nil
	}
	if truthyValues[value] {
		return true, nil
	}
	if falsyValues[value] {
		return false, nil
	}
	return false, fmt.Errorf("invalid boolean value: %q", value)
}

// ParseBoolOrDefault parses configuration input without making invalid input
// fatal to startup.
func ParseBoolOrDefault(name, value string, defaultVal bool) bool {
	parsed, err := ParseBool(value, defaultVal)
	if err != nil {
		slog.Warn("invalid boolean, using default", "setting", name, "value", value, "default", defaultVal)
		return defaultVal
	}
	return parsed
}

// IsTruthy reports whether value is one of the accepted truthy spellings.
func IsTruthy(value string) bool {
	return truthyValues[strings.ToLower(strings.TrimSpace(value))]
}

// IsFalsy reports whether value is one of the accepted falsy spellings.
func IsFalsy(value string) bool {
	return falsyValues[strings.ToLower(strings.TrimSpace(value))]
}
