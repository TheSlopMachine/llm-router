package luaplugin

import (
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	lua "github.com/TheSlopMachine/gopher-lua"

	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin/spec"
)

const contractPath = "../../../docs/PLUGIN-API.md"

var (
	backticked  = regexp.MustCompile("`([^`]+)`")
	parenthesis = regexp.MustCompile(`\([^)]*\)`)
)

// indexNames maps the index labels that carry extra words to registry names.
var indexNames = map[string]string{
	"HTTP client (ctx.http, try.http, container:http)": "HTTP client",
	"store (ctx.storage(namespace))":                   "store",
	"container, compose project":                       "container",
	"test case t":                                      "test case",
}

// readIndex returns the rows of one API index table: name to member names.
func readIndex(t *testing.T, heading string) map[string][]string {
	t.Helper()
	source, err := os.ReadFile(contractPath)
	if err != nil {
		t.Fatalf("read contract: %v", err)
	}
	text := strings.ReplaceAll(string(source), "\r\n", "\n")
	_, index, found := strings.Cut(text, "\n## API index\n")
	if !found {
		t.Fatal("the contract has no API index")
	}
	_, table, found := strings.Cut(index, "\n### "+heading+"\n")
	if !found {
		t.Fatalf("the API index has no %s table", heading)
	}
	table, _, _ = strings.Cut(table, "\n### ")
	table, _, _ = strings.Cut(table, "\n## ")
	rows := map[string][]string{}
	separator := false
	for _, line := range strings.Split(table, "\n") {
		if !strings.HasPrefix(line, "|") {
			continue
		}
		if strings.HasPrefix(line, "|--") {
			separator = true
			continue
		}
		if !separator {
			continue
		}
		cells := strings.Split(line, "|")
		if len(cells) != 5 {
			t.Fatalf("index row has %d cells, want 3: %s", len(cells)-2, line)
		}
		name := strings.ReplaceAll(strings.TrimSpace(cells[1]), "`", "")
		if mapped, ok := indexNames[name]; ok {
			name = mapped
		}
		if _, duplicate := rows[name]; duplicate {
			t.Fatalf("the index lists %s twice", name)
		}
		members := []string{}
		for _, match := range backticked.FindAllStringSubmatch(parenthesis.ReplaceAllString(cells[2], ""), -1) {
			members = append(members, match[1])
		}
		rows[name] = members
	}
	return rows
}

func compareIndex(t *testing.T, heading string, registry map[string][]string) {
	t.Helper()
	index := readIndex(t, heading)
	for name, members := range registry {
		documented, ok := index[name]
		if !ok {
			t.Errorf("%s: %q is in the registry, not in the API index", heading, name)
			continue
		}
		for _, member := range members {
			if !slices.Contains(documented, member) {
				t.Errorf("%s: %q lacks %q in the API index", heading, name, member)
			}
		}
		for _, member := range documented {
			if !slices.Contains(members, member) {
				t.Errorf("%s: %q lacks %q in the registry", heading, name, member)
			}
		}
	}
	for name := range index {
		if _, ok := registry[name]; !ok {
			t.Errorf("%s: %q is in the API index, not in the registry", heading, name)
		}
	}
}

func memberNames(members []spec.Member) []string {
	names := make([]string, len(members))
	for i, member := range members {
		names[i] = member.Name
	}
	return names
}

func TestContractIndexMatchesTheRegistry(t *testing.T) {
	modules := map[string][]string{}
	for _, module := range spec.Modules {
		modules[module.Name] = memberNames(module.Members)
	}
	compareIndex(t, "Modules", modules)

	objects := map[string][]string{}
	for _, object := range spec.Objects {
		objects[object.Name] = memberNames(object.Members)
	}
	compareIndex(t, "Objects", objects)

	declarations := map[string][]string{}
	for _, declaration := range spec.Declarations {
		if declaration.Parent == "" {
			declarations[declaration.Name] = declaration.Names()
		}
	}
	compareIndex(t, "Declarations", declarations)
}

func TestReaderListsMatchTheRegistry(t *testing.T) {
	if hooks := spec.Lifecycle.Names(); !slices.Equal(sorted(hooks), sorted(LifecycleHooks)) {
		t.Errorf("lifecycle hooks: registry %v, reader %v", hooks, LifecycleHooks)
	}
	provider := spec.Provider.Names()
	for _, handler := range RequestHandlers {
		if !slices.Contains(provider, handler) {
			t.Errorf("the registry has no provider field %q", handler)
		}
	}
}

func sorted(names []string) []string {
	return slices.Sorted(slices.Values(names))
}

// bareSource loads no module but plugin, so a test can open each other module
// for the first time.
const bareSource = `
local plugin = require("plugin")

plugin.manifest { id = "test/bare", name = "Bare", version = "1.0.0", api = "3.0", hosts = { "example.com" } }
plugin.provider("bare", {
  models = { { name = "bare" } },
  chat = function(ctx, request, reply) reply:text("x") end,
})
`

func TestModulesExportTheRegistryMembers(t *testing.T) {
	service := newService(nil)
	program, err := newProgram("test/bare", []byte(bareSource), nil)
	if err != nil {
		t.Fatalf("program: %v", err)
	}
	widgets := slices.Concat(containerWidgets, leafWidgets, inputWidgets)
	for _, module := range spec.Modules {
		if module.Name == "test" {
			continue // Only the test runner serves this module.
		}
		// Opening a module may load others, so each one gets a fresh state.
		sb, err := service.newSandbox(program, loadDryRun)
		if err != nil {
			t.Fatalf("sandbox: %v", err)
		}
		t.Cleanup(sb.L.Close)
		opener := sb.opener(module.Name)
		if opener == nil {
			t.Errorf("no module %q in the runtime", module.Name)
			continue
		}
		table, ok := opener().(*lua.LTable)
		if !ok {
			t.Errorf("module %q is not a table", module.Name)
			continue
		}
		names := memberNames(module.Members)
		for _, name := range names {
			var value lua.LValue = table
			for _, part := range strings.Split(name, ".") {
				value = sb.L.GetField(value, part)
			}
			if value == lua.LNil {
				t.Errorf("module %q does not export %q", module.Name, name)
			}
		}
		table.ForEach(func(key, _ lua.LValue) {
			name := key.String()
			nested := slices.ContainsFunc(names, func(member string) bool { return strings.HasPrefix(member, name+".") })
			if nested || slices.Contains(names, name) || module.Name == "ui" && slices.Contains(widgets, name) {
				return
			}
			t.Errorf("module %q exports %q, which the registry lacks", module.Name, name)
		})
	}
}

// contractSection returns the contract text between a heading and the next
// heading of the same or a higher level.
func contractSection(t *testing.T, heading string) string {
	t.Helper()
	raw, err := os.ReadFile(contractPath)
	if err != nil {
		t.Fatalf("read the contract: %v", err)
	}
	_, body, found := strings.Cut(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n"+heading+"\n")
	if !found {
		t.Fatalf("the contract has no %q", heading)
	}
	level := strings.Index(heading, " ")
	if end := regexp.MustCompile(`(?m)^#{1,` + strconv.Itoa(level) + `} `).FindStringIndex(body); end != nil {
		body = body[:end[0]]
	}
	return body
}

func TestContractLimitsMatchTheRegistry(t *testing.T) {
	rows := map[string]string{}
	for line := range strings.Lines(contractSection(t, "## Limits")) {
		if cells := strings.Split(line, "|"); len(cells) >= 4 {
			rows[strings.TrimSpace(cells[1])] = strings.Join(cells[2:], "|")
		}
	}
	for _, row := range spec.LimitRows() {
		value, found := rows[row.Name]
		if !found {
			t.Errorf("the contract has no limit row %q", row.Name)
			continue
		}
		for _, phrase := range row.Phrases {
			if !strings.Contains(value, phrase) {
				t.Errorf("limit row %q does not say %q", row.Name, phrase)
			}
		}
	}
}

func TestWidgetCatalogMatchesTheRegistry(t *testing.T) {
	catalog := contractSection(t, "### Widget catalog")
	name := regexp.MustCompile(`^[a-z_]+$`)
	widgets := map[string]spec.Widget{}
	for _, widget := range spec.Widgets {
		widgets[widget.Name] = widget
		if !strings.Contains(catalog, "`"+widget.Name+"`") && !strings.Contains(catalog, "ui."+widget.Name+" ") {
			t.Errorf("the catalog lacks the widget %q", widget.Name)
		}
	}
	for line := range strings.Lines(catalog) {
		cells := strings.Split(line, "|")
		if len(cells) < 4 {
			continue
		}
		var owners []spec.Widget
		for _, match := range backticked.FindAllStringSubmatch(cells[1], -1) {
			widget, found := widgets[match[1]]
			if !found {
				t.Errorf("the registry lacks the widget %q", match[1])
				continue
			}
			owners = append(owners, widget)
		}
		props := strings.Join(cells[2:], "|")
		for _, widget := range owners {
			for _, prop := range widget.Props {
				if !regexp.MustCompile("`[^`]*\\b" + prop.Name + "\\b[^`]*`").MatchString(props) {
					t.Errorf("the catalog row of %q lacks the prop %q", widget.Name, prop.Name)
				}
			}
		}
		for _, match := range backticked.FindAllStringSubmatch(parenthesis.ReplaceAllString(props, ""), -1) {
			if !name.MatchString(match[1]) || match[1] == "true" || match[1] == "false" {
				continue
			}
			known := slices.ContainsFunc(owners, func(widget spec.Widget) bool {
				return slices.ContainsFunc(slices.Concat(widget.Props, spec.InputProps), func(prop spec.Field) bool {
					return prop.Name == match[1]
				})
			})
			if len(owners) > 0 && !known {
				t.Errorf("the registry lacks the prop %q of %q", match[1], owners[0].Name)
			}
		}
	}
}

// serverProps never reach the dashboard under their own name: the server
// checks them or sends another form.
var serverProps = []string{"max_length", "max_size", "pattern", "topic", "every", "after"}

func TestDashboardNodeTypeCoversTheWidgets(t *testing.T) {
	raw, err := os.ReadFile("../../../web/src/lib/types.ts")
	if err != nil {
		t.Fatalf("read the dashboard types: %v", err)
	}
	_, body, found := strings.Cut(strings.ReplaceAll(string(raw), "\r\n", "\n"), "export interface ViewNode {\n")
	if !found {
		t.Fatal("the dashboard has no ViewNode type")
	}
	body, _, _ = strings.Cut(body, "\n}")
	fields := map[string]bool{}
	for _, match := range regexp.MustCompile(`(?m)^  ([a-z_]+)\??:`).FindAllStringSubmatch(body, -1) {
		fields[match[1]] = true
	}
	for _, widget := range spec.Widgets {
		props := widget.Props
		if widget.Kind == spec.InputWidget {
			props = slices.Concat(props, spec.InputProps)
		}
		for _, prop := range props {
			if !fields[prop.Name] && !slices.Contains(serverProps, prop.Name) {
				t.Errorf("ViewNode lacks %q of the widget %q", prop.Name, widget.Name)
			}
		}
	}
}
