package config

import (
	"strings"
)

func canonicalConfigLinesToRuntime(lines map[string]int) map[string]int {
	result := make(map[string]int, len(lines))
	for canonicalPath, line := range lines {
		values := map[string]any{}
		setValue(values, canonicalPath, "__config_origin_marker__")
		runtimeValues := canonicalConfigValuesToRuntime(values)
		if runtimePath := configOriginMarkerPath(runtimeValues, ""); runtimePath != "" {
			result[runtimePath] = line
		} else {
			result[canonicalPath] = line
		}
	}
	return result
}

func configOriginMarkerPath(values map[string]any, prefix string) string {
	for key, value := range values {
		path := key
		if prefix != "" {
			path = prefix + "." + key
		}
		if value == "__config_origin_marker__" {
			return path
		}
		if nested, ok := value.(map[string]any); ok {
			if found := configOriginMarkerPath(nested, path); found != "" {
				return found
			}
		}
		if nested, ok := value.([]any); ok {
			for _, item := range nested {
				if item == "__config_origin_marker__" {
					return path
				}
			}
		}
	}
	return ""
}

func canonicalPathForRuntimePath(runtimePath string) string {
	values := map[string]any{}
	setValue(values, runtimePath, true)
	canonical := runtimeConfigValuesToCanonical(values)
	var find func(map[string]any, string) string
	find = func(current map[string]any, prefix string) string {
		for key, value := range current {
			path := key
			if prefix != "" {
				path = prefix + "." + key
			}
			if value == true {
				return path
			}
			if nested, ok := value.(map[string]any); ok {
				if found := find(nested, path); found != "" {
					return found
				}
			}
		}
		return ""
	}
	return find(canonical, "")
}

var canonicalRuntimeSections = map[string]string{
	"db":            "server.database",
	"cache":         "server.cache",
	"log":           "server.logs",
	"ssl":           "server.ssl",
	"compression":   "server.compression",
	"security":      "server.security",
	"notify":        "server.notifications",
	"contact":       "server.contact",
	"page":          "server.pages",
	"token":         "server.tokens",
	"proxy":         "server.trusted_proxies",
	"scheduler":     "server.scheduler",
	"backup":        "server.backup",
	"tor":           "server.tor",
	"i2p":           "server.i2p",
	"geoip":         "server.geoip",
	"privacy":       "server.privacy",
	"tracking":      "server.tracking",
	"branding":      "server.branding",
	"seo":           "server.seo",
	"debug":         "server.debug",
	"url_detection": "server.url_detection",
	"i18n":          "server.i18n",
	"maintenance":   "server.maintenance",
	"healthz":       "server.healthz",
	"update":        "server.update",
	"restore":       "server.restore",
}

var canonicalRateLimitSections = map[string]struct{}{
	"read": {}, "write": {}, "health": {}, "strict": {}, "auth_failures": {},
}

func canonicalConfigValuesToRuntime(values map[string]any) map[string]any {
	result := normalizeLegacyServerLayout(cloneMap(values))
	if pid, exists := valueAt(result, "server.pid"); exists {
		deleteValue(result, "server.pid")
		setValue(result, "server.pidfile", cloneValue(pid))
	}
	if backupPassword, exists := valueAt(result, "backup.encryption.password"); exists {
		deleteValue(result, "backup.encryption.password")
		setValue(result, "server.backup.encryption_password", cloneValue(backupPassword))
	}
	for section, runtimePath := range canonicalRuntimeSections {
		canonical, exists := result[section]
		if !exists {
			continue
		}
		delete(result, section)
		moveCanonicalTree(result, canonical, section, runtimePath)
	}
	if canonicalMetrics, exists := result["metrics"]; exists {
		delete(result, "metrics")
		moveCanonicalMetrics(result, canonicalMetrics)
	}
	if canonical, exists := result["limit"]; exists {
		delete(result, "limit")
		moveCanonicalLimitTree(result, canonical)
	}
	if canonicalWeb, ok := result["web"].(map[string]any); ok {
		if csrf, exists := canonicalWeb["csrf"]; exists {
			delete(canonicalWeb, "csrf")
			moveCanonicalTree(result, csrf, "web.csrf", "server.csrf")
		}
		if cors, exists := canonicalWeb["cors"]; exists {
			delete(canonicalWeb, "cors")
			setValue(result, "server.cors.allowed_origins", canonicalCORSOrigins(cors))
		}
	}
	for _, role := range mapAt(result, "server.contact") {
		roleValues, ok := role.(map[string]any)
		if !ok {
			continue
		}
		webhooks, ok := roleValues["webhooks"].(map[string]any)
		if !ok {
			continue
		}
		if nested, ok := webhooks["webhooks"].(map[string]any); ok {
			for name, value := range nested {
				setValueIfMissing(webhooks, name, value)
			}
			delete(webhooks, "webhooks")
		}
	}
	return result
}

func normalizeLegacyServerLayout(values map[string]any) map[string]any {
	server, ok := values["server"].(map[string]any)
	if !ok {
		return values
	}
	sections := map[string]string{
		"database": "db", "db": "db", "cache": "cache", "logs": "log", "log": "log", "logging": "log",
		"ssl": "ssl", "compression": "compression", "security": "security",
		"notifications": "notify", "notify": "notify", "email": "notify", "contact": "contact",
		"pages": "page", "page": "page", "tokens": "token", "trusted_proxies": "proxy", "proxy": "proxy",
		"scheduler": "scheduler", "schedule": "scheduler", "backup": "backup",
		"tor": "tor", "i2p": "i2p", "geoip": "geoip", "privacy": "privacy", "metrics": "metrics",
		"tracking": "tracking", "branding": "branding", "seo": "seo", "debug": "debug",
		"url_detection": "url_detection", "i18n": "i18n", "maintenance": "maintenance",
		"healthz": "healthz", "rate_limit": "limit", "limit": "limit", "limits": "limit",
		"users": "user", "user": "user", "orgs": "org", "org": "org", "data": "data", "update": "update",
	}
	for oldSection, canonicalSection := range sections {
		legacy, exists := server[oldSection]
		if !exists {
			continue
		}
		delete(server, oldSection)
		if oldSection == "email" {
			moveCanonicalLegacyTree(values, legacy, "server.email", "notify.email")
			continue
		}
		if oldSection == "schedule" {
			if tasks, ok := legacy.(map[string]any); ok {
				for taskName, task := range tasks {
					if _, isTaskMap := task.(map[string]any); !isTaskMap {
						setValueIfMissing(values, "scheduler."+taskName+".schedule", task)
						continue
					}
					moveCanonicalLegacyTree(values, task, "server.schedule."+taskName, "scheduler."+taskName)
				}
			}
			continue
		}
		moveCanonicalLegacyTree(values, legacy, "server."+oldSection, canonicalSection)
	}
	if pid, exists := server["pidfile"]; exists {
		delete(server, "pidfile")
		if _, canonical := server["pid"]; !canonical {
			server["pid"] = pid
		}
	}
	if cors, exists := server["cors"]; exists {
		delete(server, "cors")
		if _, canonical := valueAt(values, "web.cors"); !canonical {
			setValue(values, "web.cors", cors)
		}
	}
	if csrf, exists := server["csrf"]; exists {
		delete(server, "csrf")
		if _, canonical := valueAt(values, "web.csrf"); !canonical {
			setValue(values, "web.csrf", csrf)
		}
	}
	return values
}

func moveCanonicalLegacyTree(values map[string]any, raw any, legacyPath, canonicalPath string) {
	legacy, ok := raw.(map[string]any)
	if !ok {
		if _, exists := valueAt(values, canonicalPath); !exists {
			setValue(values, canonicalPath, cloneValue(raw))
		}
		return
	}
	if canonicalPath == "branding.tagline" || canonicalPath == "branding.description" || strings.HasPrefix(canonicalPath, "branding.content.") && strings.HasSuffix(canonicalPath, ".body") {
		setValueIfMissing(values, canonicalPath, raw)
		return
	}
	for key, value := range legacy {
		oldPath := legacyPath + "." + key
		newKey := key
		if canonicalPath == "log" {
			switch key {
			case "format":
				newKey = "type"
			case "filename":
				newKey = "file"
			}
		}
		if canonicalPath == "notify" && (key == "email" || key == "webhook") {
			newKey = key
		}
		if canonicalPath == "notify" && key == "email" {
			moveCanonicalLegacyTree(values, value, oldPath, "notify.email")
			continue
		}
		if canonicalPath == "notify.email" {
			switch key {
			case "smtp":
				if smtp, ok := value.(map[string]any); ok {
					for field, fieldValue := range smtp {
						if field == "host" || field == "port" || field == "username" || field == "password" || field == "tls" {
							field = "smtp_" + field
						}
						if _, exists := valueAt(values, "notify.email."+field); !exists {
							setValue(values, "notify.email."+field, cloneValue(fieldValue))
						}
					}
				}
				continue
			case "from":
				if from, ok := value.(map[string]any); ok {
					for field, fieldValue := range from {
						if field == "name" || field == "email" {
							field = "from_" + field
						}
						setValueIfMissing(values, "notify.email."+field, fieldValue)
					}
				}
				continue
			}
		}
		if canonicalPath == "db" && key == "type" {
			newKey = "driver"
		}
		if canonicalPath == "log" && key == "loki" {
			if loki, ok := value.(map[string]any); ok {
				for field, fieldValue := range loki {
					switch field {
					case "push_url":
						field = "url"
					case "tenant_id":
						field = "tenant"
					case "auth_bearer_token":
						setValueIfMissing(values, "metrics.loki.token.push", fieldValue)
						continue
					}
					setValueIfMissing(values, "metrics.loki."+field, fieldValue)
				}
			}
			continue
		}
		newPath := canonicalPath + "." + newKey
		if nested, ok := value.(map[string]any); ok {
			moveCanonicalLegacyTree(values, nested, oldPath, newPath)
			continue
		}
		parts := strings.Split(newPath, ".")
		if len(parts) > 4 {
			newPath = strings.Join(parts[:3], ".") + "." + strings.Join(parts[3:], "_")
		}
		setValueIfMissing(values, newPath, value)
	}
}

func setValueIfMissing(values map[string]any, path string, value any) {
	if _, exists := valueAt(values, path); !exists {
		setValue(values, path, cloneValue(value))
	}
}

func runtimeConfigValuesToCanonical(values map[string]any) map[string]any {
	result := cloneMap(values)
	if smtp, exists := valueAt(result, "server.notifications.email.smtp"); exists {
		if settings, ok := smtp.(map[string]any); ok {
			for runtimeKey, canonicalKey := range map[string]string{"host": "smtp_host", "port": "smtp_port", "username": "smtp_username", "password": "smtp_password", "tls": "smtp_tls"} {
				if value, ok := settings[runtimeKey]; ok {
					setValueIfMissing(result, "notify.email."+canonicalKey, value)
				}
			}
		}
		deleteValue(result, "server.notifications.email.smtp")
	}
	if from, exists := valueAt(result, "server.notifications.email.from"); exists {
		if settings, ok := from.(map[string]any); ok {
			for runtimeKey, canonicalKey := range map[string]string{"name": "from_name", "email": "from_email"} {
				if value, ok := settings[runtimeKey]; ok {
					setValueIfMissing(result, "notify.email."+canonicalKey, value)
				}
			}
		}
		deleteValue(result, "server.notifications.email.from")
	}
	if loki, exists := valueAt(result, "server.logs.remote.loki"); exists {
		deleteValue(result, "server.logs.remote.loki")
		moveRuntimeLokiToCanonicalMetrics(result, loki)
	}
	if metrics, exists := valueAt(result, "server.metrics"); exists {
		moveRuntimeMetricsToCanonical(result, metrics)
		deleteValue(result, "server.metrics")
	}
	for section, runtimePath := range canonicalRuntimeSections {
		if runtime, exists := valueAt(result, runtimePath); exists {
			deleteValue(result, runtimePath)
			moveRuntimeTree(result, runtime, runtimePath, section)
		}
	}
	for _, runtimePath := range []string{"server.limits", "server.rate_limit"} {
		if runtime, exists := valueAt(result, runtimePath); exists {
			deleteValue(result, runtimePath)
			moveRuntimeTree(result, runtime, runtimePath, "limit")
		}
	}
	if pidFile, exists := valueAt(result, "server.pidfile"); exists {
		deleteValue(result, "server.pidfile")
		setValue(result, "server.pid", cloneValue(pidFile))
	}
	if cors, exists := valueAt(result, "server.cors.allowed_origins"); exists {
		deleteValue(result, "server.cors.allowed_origins")
		setValue(result, "web.cors", cloneValue(cors))
	}
	deleteValue(result, "server.cors")
	if csrf, exists := valueAt(result, "server.csrf"); exists {
		deleteValue(result, "server.csrf")
		moveRuntimeTree(result, csrf, "server.csrf", "web.csrf")
	}
	return result
}

func moveCanonicalMetrics(result map[string]any, raw any) {
	metrics, ok := raw.(map[string]any)
	if !ok {
		setValue(result, "server.metrics", cloneValue(raw))
		return
	}
	for key, value := range metrics {
		switch key {
		case "prometheus", "grafana":
			group, isMap := value.(map[string]any)
			if !isMap {
				setValue(result, "server.metrics."+key, cloneValue(value))
				continue
			}
			for field, fieldValue := range group {
				if field == "token" {
					setValue(result, "server.metrics.auth.tokens."+key, cloneValue(fieldValue))
				} else {
					setValue(result, "server.metrics."+key+"."+field, cloneValue(fieldValue))
				}
			}
		case "loki":
			loki, isMap := value.(map[string]any)
			if !isMap {
				setValue(result, "server.metrics.loki", cloneValue(value))
				continue
			}
			for field, fieldValue := range loki {
				switch field {
				case "url":
					setValue(result, "server.logs.remote.loki.push_url", cloneValue(fieldValue))
				case "username", "password":
					setValue(result, "server.logs.remote.loki.auth."+field, cloneValue(fieldValue))
				case "token":
					tokens, isMap := fieldValue.(map[string]any)
					if !isMap {
						setValue(result, "server.logs.remote.loki.auth.bearer_token", cloneValue(fieldValue))
						continue
					}
					if push, exists := tokens["push"]; exists {
						setValue(result, "server.logs.remote.loki.auth.bearer_token", cloneValue(push))
					}
					if pull, exists := tokens["pull"]; exists {
						setValue(result, "server.metrics.auth.tokens.loki", cloneValue(pull))
					}
				default:
					setValue(result, "server.metrics.loki."+field, cloneValue(fieldValue))
				}
			}
		default:
			setValue(result, "server.metrics."+key, cloneValue(value))
		}
	}
}

func moveRuntimeMetricsToCanonical(result map[string]any, raw any) {
	metrics, ok := raw.(map[string]any)
	if !ok {
		setValue(result, "metrics", cloneValue(raw))
		return
	}
	metrics = cloneMap(metrics)
	if auth, ok := metrics["auth"].(map[string]any); ok {
		if tokens, ok := auth["tokens"].(map[string]any); ok {
			for service, value := range tokens {
				if service == "loki" {
					setValue(result, "metrics.loki.token.pull", cloneValue(value))
				} else {
					setValue(result, "metrics."+service+".token", cloneValue(value))
				}
			}
			delete(auth, "tokens")
		}
		if len(auth) == 0 {
			delete(metrics, "auth")
		}
	}
	moveRuntimeTree(result, metrics, "server.metrics", "metrics")
}

func moveRuntimeLokiToCanonicalMetrics(result map[string]any, raw any) {
	loki, ok := raw.(map[string]any)
	if !ok {
		setValue(result, "metrics.loki", cloneValue(raw))
		return
	}
	for key, value := range loki {
		switch key {
		case "push_url", "url":
			setValue(result, "metrics.loki.url", cloneValue(value))
		case "auth":
			auth, isMap := value.(map[string]any)
			if !isMap {
				continue
			}
			if token, exists := auth["bearer_token"]; exists {
				setValue(result, "metrics.loki.token.push", cloneValue(token))
			}
			for _, name := range []string{"username", "password"} {
				if credential, exists := auth[name]; exists {
					setValue(result, "metrics.loki."+name, cloneValue(credential))
				}
			}
		default:
			setValue(result, "metrics.loki."+key, cloneValue(value))
		}
	}
}

func moveRuntimeTree(result map[string]any, raw any, runtimePath, canonicalPath string) {
	if values, ok := raw.(map[string]any); ok {
		for key, value := range values {
			if runtimePath == "server.scheduler" && key == "tasks" {
				if tasks, ok := value.(map[string]any); ok {
					for taskName, task := range tasks {
						moveRuntimeTree(result, task, "server.scheduler.tasks."+taskName, "scheduler."+taskName)
					}
				}
				continue
			}
			childRuntimePath := runtimePath + "." + key
			childCanonicalPath := canonicalPath + "." + canonicalFileField(runtimePath, key)
			moveRuntimeTree(result, value, childRuntimePath, childCanonicalPath)
		}
		return
	}
	setValue(result, canonicalPath, cloneValue(raw))
}

func canonicalFileField(runtimePath, key string) string {
	if strings.HasPrefix(runtimePath, "server.contact.") && strings.HasSuffix(runtimePath, ".webhooks") {
		if strings.HasSuffix(key, "_secret") {
			return "webhooks_" + strings.TrimSuffix(key, "_secret") + "_secret"
		}
		return "webhooks_" + key
	}
	if runtimePath == "server.backup" && key == "encryption_password" {
		return "encryption.password"
	}
	if runtimePath == "server.logs" || strings.HasPrefix(runtimePath, "server.logs.") {
		switch key {
		case "format":
			return "type"
		case "filename":
			return "file"
		}
	}
	if runtimePath == "server.notifications.email.smtp" {
		switch key {
		case "host":
			return "smtp_host"
		case "port":
			return "smtp_port"
		case "username":
			return "smtp_username"
		case "password":
			return "smtp_password"
		case "tls":
			return "smtp_tls"
		}
	}
	if runtimePath == "server.notifications.email.from" {
		switch key {
		case "name":
			return "from_name"
		case "email":
			return "from_email"
		}
	}
	return key
}

func moveCanonicalLimitTree(result map[string]any, raw any) {
	limit, ok := raw.(map[string]any)
	if !ok {
		setValue(result, "server.limits", cloneValue(raw))
		return
	}
	for key, value := range limit {
		if _, isRateClass := canonicalRateLimitSections[key]; isRateClass || key == "global_burst" || key == "auth_failures" {
			setValue(result, "server.rate_limit."+key, cloneValue(value))
			continue
		}
		setValue(result, "server.limits."+key, cloneValue(value))
	}
}

func moveCanonicalTree(result map[string]any, raw any, canonicalPath, runtimePath string) {
	if values, ok := raw.(map[string]any); ok {
		for key, value := range values {
			if canonicalPath == "scheduler" && key == "tasks" {
				if tasks, ok := value.(map[string]any); ok {
					for taskName, task := range tasks {
						moveCanonicalTree(result, task, "scheduler."+taskName, runtimePath+".tasks."+taskName)
					}
				}
				continue
			}
			childCanonicalPath := canonicalPath + "." + key
			childRuntimePath := runtimePath + "." + canonicalRuntimeField(canonicalPath, key)
			if canonicalPath == "scheduler" && key != "timezone" && key != "catch_up_window" {
				childRuntimePath = runtimePath + ".tasks." + key
			}
			moveCanonicalTree(result, value, childCanonicalPath, childRuntimePath)
		}
		return
	}
	setValue(result, runtimePath, cloneValue(raw))
}

func canonicalRuntimeField(canonicalPath, key string) string {
	if canonicalPath == "notify.email" {
		switch key {
		case "smtp_host":
			return "smtp.host"
		case "smtp_port":
			return "smtp.port"
		case "smtp_username":
			return "smtp.username"
		case "smtp_password":
			return "smtp.password"
		case "smtp_tls":
			return "smtp.tls"
		case "from_name":
			return "from.name"
		case "from_email":
			return "from.email"
		}
	}
	if strings.HasPrefix(canonicalPath, "contact.") && strings.HasPrefix(key, "webhooks_") {
		name := strings.TrimPrefix(key, "webhooks_")
		if strings.HasSuffix(name, "_secret") {
			name = strings.TrimSuffix(name, "_secret") + "_secret"
		}
		return "webhooks." + name
	}
	if canonicalPath == "log" || strings.HasPrefix(canonicalPath, "log.") {
		switch key {
		case "type":
			return "format"
		case "file":
			return "filename"
		}
	}
	if canonicalPath == "notify.email" {
		switch key {
		case "smtp_host":
			return "smtp.host"
		case "smtp_port":
			return "smtp.port"
		case "smtp_username":
			return "smtp.username"
		case "smtp_password":
			return "smtp.password"
		case "smtp_tls":
			return "smtp.tls"
		case "from_name":
			return "from.name"
		case "from_email":
			return "from.email"
		}
	}
	return key
}

func canonicalCORSOrigins(value any) any {
	switch typed := value.(type) {
	case []any:
		return cloneValue(typed)
	case []string:
		origins := make([]any, len(typed))
		for index, origin := range typed {
			origins[index] = origin
		}
		return origins
	case string:
		if strings.TrimSpace(typed) == "" {
			return []any{}
		}
		parts := strings.Split(typed, ",")
		origins := make([]any, 0, len(parts))
		for _, part := range parts {
			if origin := strings.TrimSpace(part); origin != "" {
				origins = append(origins, origin)
			}
		}
		return origins
	default:
		return cloneValue(value)
	}
}
