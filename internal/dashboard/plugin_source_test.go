package dashboard

import (
	"fmt"
	"strings"
)

// testPluginSource builds a minimal Plugin API 3.0 source with one keyless
// chat provider. api overrides the manifest API version when set.
func testPluginSource(id, name, version, typeKey string, hosts []string, api string) string {
	if api == "" {
		api = "3.0"
	}
	quoted := make([]string, 0, len(hosts))
	for _, host := range hosts {
		quoted = append(quoted, fmt.Sprintf("%q", host))
	}
	return fmt.Sprintf(`local plugin = require("plugin")

plugin.manifest { id = %q, name = %q, version = %q, api = %q, hosts = { %s } }

plugin.provider(%q, {
  chat = function(ctx, request, reply) reply:finish("stop") end,
})
`, id, name, version, api, strings.Join(quoted, ", "), typeKey)
}
