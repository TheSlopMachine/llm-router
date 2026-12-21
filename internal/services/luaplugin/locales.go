package luaplugin

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin/lualib"
)

// routerLocales are the router's own messages used by the ready-made views.
var routerLocales = map[string]map[string]string{
	"en": {
		"router.save":           "Save",
		"router.api_key":        "API key",
		"router.raw_json":       "Raw JSON",
		"router.raw_json_hint":  "Paste the credential data as a JSON object.",
		"router.sign_in":        "Sign in",
		"router.device_code":    "Code",
		"router.open_link":      "Open the sign-in page",
		"router.waiting":        "Waiting for sign-in. Checks every {seconds} s.",
		"router.expired":        "The code expired. Start again.",
		"router.start_over":     "Start over",
		"router.meter.requests": "Requests",
		"router.meter.tokens":   "Tokens",
		"router.hook_failed":    "The {hook} hook fails",
		"router.saved":          "Saved",
	},
	"ru": {
		"router.save":           "Сохранить",
		"router.api_key":        "API-ключ",
		"router.raw_json":       "JSON",
		"router.raw_json_hint":  "Вставьте данные учётной записи как объект JSON.",
		"router.sign_in":        "Войти",
		"router.device_code":    "Код",
		"router.open_link":      "Открыть страницу входа",
		"router.waiting":        "Ожидание входа. Проверка каждые {seconds} с.",
		"router.expired":        "Срок кода истёк. Начните заново.",
		"router.start_over":     "Начать заново",
		"router.meter.requests": "Запросы",
		"router.meter.tokens":   "Токены",
		"router.hook_failed":    "Хук {hook} завершается с ошибкой",
		"router.saved":          "Сохранено",
	},
}

// NormalizeLocale reduces a locale tag to its language code.
func NormalizeLocale(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	if index := strings.IndexAny(value, "-_"); index > 0 {
		value = value[:index]
	}
	if value == "" {
		return "en"
	}
	return value
}

// NegotiateLocale picks the dashboard locale from a query value or an
// Accept-Language header.
func NegotiateLocale(queryValue, acceptLanguage string) string {
	if queryValue != "" {
		return NormalizeLocale(queryValue)
	}
	for _, part := range strings.Split(acceptLanguage, ",") {
		tag := strings.TrimSpace(strings.SplitN(part, ";", 2)[0])
		if tag != "" && tag != "*" {
			return NormalizeLocale(tag)
		}
	}
	return "en"
}

// lookupLocale finds key in locales for locale, then en.
func lookupLocale(locales map[string]map[string]string, key, locale string) (string, bool) {
	if entries, ok := locales[locale]; ok {
		if value, ok := entries[key]; ok {
			return value, true
		}
	}
	if entries, ok := locales["en"]; ok {
		if value, ok := entries[key]; ok {
			return value, true
		}
	}
	return "", false
}

// Translate renders a declaration text for locale.
func (descriptor *Descriptor) Translate(text Text, locale string) string {
	if text.Key == "" {
		return text.Plain
	}
	value, ok := lookupLocale(descriptor.Locales, text.Key, NormalizeLocale(locale))
	if !ok {
		value, ok = lookupLocale(routerLocales, text.Key, NormalizeLocale(locale))
	}
	if !ok {
		value = text.Key
	}
	return fillVariables(value, func(name string) (string, bool) {
		variable, ok := text.Variables[name]
		if !ok {
			return "", false
		}
		return formatVariable(variable), true
	})
}

// formatVariable renders a message variable the way Lua tostring would.
func formatVariable(value any) string {
	switch typed := value.(type) {
	case string:
		return typed
	case float64:
		return lualib.FormatNumber(typed)
	case bool:
		if typed {
			return "true"
		}
		return "false"
	case nil:
		return "nil"
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return fmt.Sprint(value)
	}
	return string(encoded)
}

// translateKey resolves a message key for a running program.
func (s *Service) translateKey(program *program, key, locale string) string {
	locale = NormalizeLocale(locale)
	if program != nil && program.descriptor != nil {
		if value, ok := lookupLocale(program.descriptor.Locales, key, locale); ok {
			return value
		}
	}
	if value, ok := lookupLocale(routerLocales, key, locale); ok {
		return value
	}
	s.getLogger().Warn("Plugin message key is missing", "key", key, "locale", locale)
	return key
}

// knownRouterKey reports whether key is one of the router's own messages.
func knownRouterKey(key string) bool {
	_, ok := routerLocales["en"][key]
	return ok
}
