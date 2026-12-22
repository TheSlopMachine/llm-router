// Package modelname brings the names providers give one model to a common
// form, so public model data matches them.
package modelname

import (
	"regexp"
	"strings"
)

var separators = regexp.MustCompile(`[^a-z0-9]+`)

// Normalize keeps the last path segment of a name in lower case with every
// run of other characters as one dash: "Qwen/Qwen3.8-27B" is "qwen3-8-27b".
func Normalize(name string) string {
	name = strings.ToLower(strings.TrimSpace(name))
	if index := strings.LastIndex(name, "/"); index >= 0 {
		name = name[index+1:]
	}
	return strings.Trim(separators.ReplaceAllString(name, "-"), "-")
}

var (
	dateSuffix      = regexp.MustCompile(`-(\d{8}|\d{4}-\d{2}-\d{2}|\d{4})$`)
	releaseSuffixes = []string{"preview", "latest", "instruct", "it", "chat", "free", "exp"}
)

// StripSuffixes removes release dates and release words from the end of a
// normalized name: "gemini-3-flash-preview" is "gemini-3-flash".
func StripSuffixes(key string) string {
	for {
		before := key
		key = dateSuffix.ReplaceAllString(key, "")
		for _, suffix := range releaseSuffixes {
			key = strings.TrimSuffix(key, "-"+suffix)
		}
		if key == before {
			return key
		}
	}
}

// Index finds the entry of a model name. The name may carry a vendor prefix
// ("openai/gpt-oss-120b"), dots or a release suffix ("-preview",
// "-20250514"). An exact name wins over one without its suffixes.
type Index[T any] struct {
	exact map[string]T
	loose map[string]T
}

// Add enters a value under a name. When the name is taken, replace decides
// whether the new value wins over the current one.
func (index *Index[T]) Add(name string, value T, replace func(current T) bool) {
	key := Normalize(name)
	if key == "" {
		return
	}
	if index.exact == nil {
		index.exact, index.loose = map[string]T{}, map[string]T{}
	}
	if current, taken := index.exact[key]; !taken || replace(current) {
		index.exact[key] = value
	}
	stripped := StripSuffixes(key)
	if current, taken := index.loose[stripped]; !taken || replace(current) {
		index.loose[stripped] = value
	}
}

// Find returns the entry of a name.
func (index *Index[T]) Find(name string) (T, bool) {
	key := Normalize(name)
	if value, ok := index.exact[key]; ok {
		return value, true
	}
	stripped := StripSuffixes(key)
	if value, ok := index.exact[stripped]; ok {
		return value, true
	}
	value, ok := index.loose[stripped]
	return value, ok
}
