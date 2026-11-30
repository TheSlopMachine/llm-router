// Package i18n holds the text llm-router prints for a person: help, errors
// and status labels of its own commands. The lifecycle framework picks the
// language and owns the text of its commands. Event messages, JSON output,
// config values, command and flag names stay English because scripts and
// docs/EVENT-KEYS.md depend on their exact text.
package i18n

import "github.com/TheSlopMachine/lifecycle/text"

// Catalog is the English and Russian text of llm-router.
var Catalog = text.Catalog{text.English: english, text.Russian: russian}

func init() {
	text.Register(Catalog)
}

// T returns the text for key in the current language, formatted with
// arguments.
func T(key string, arguments ...any) string {
	return text.T(key, arguments...)
}

// Wrap returns err prefixed with the translated message for key.
func Wrap(err error, key string, arguments ...any) error {
	return text.Wrap(err, key, arguments...)
}
