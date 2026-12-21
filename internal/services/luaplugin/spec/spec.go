// Package spec is the single registry of the plugin API surface: modules,
// objects, declaration tables, and their members and fields. The runtime
// validates declarations against it, `plugin stubs` renders it, and a test
// compares it with the API index in docs/PLUGIN-API.md.
package spec

// Member is one function or value of a module or an object.
type Member struct {
	Name string
	// Type uses LuaLS notation. Methods take self first.
	Type string
	Doc  string
}

// Module is one value that require returns.
type Module struct {
	Name    string
	Members []Member
}

// Object is one value the router hands to plugin code. Class is its
// type name in the stubs.
type Object struct {
	Name    string
	Class   string
	Members []Member
}

// Field is one key of a declaration table. Type uses LuaLS notation.
type Field struct {
	Name string
	Type string
	Doc  string
}

// Declaration is one table a plugin writes. Parent names the declaration that
// contains it, and is empty for the ones the API index lists.
type Declaration struct {
	Name   string
	Parent string
	Fields []Field
	// Items is the type of the array part, empty when there is none.
	Items string
}

// Names returns the field names in declaration order.
func (d Declaration) Names() []string {
	names := make([]string, len(d.Fields))
	for i, field := range d.Fields {
		names[i] = field.Name
	}
	return names
}
