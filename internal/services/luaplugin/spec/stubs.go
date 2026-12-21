package spec

import (
	"fmt"
	"strings"
)

// typesFile holds every class the module files refer to.
const typesFile = "types.lua"

// Class returns the type name of a declaration: its words joined, each with
// a capital letter.
func (d Declaration) Class() string {
	var name strings.Builder
	for _, word := range strings.Fields(d.Name) {
		name.WriteString(strings.ToUpper(word[:1]) + word[1:])
	}
	return name.String()
}

// Stubs renders the registry as LuaLS definition files, keyed by file name.
// Each module has its own file, because LuaLS resolves require by file.
func Stubs() map[string]string {
	files := map[string]string{typesFile: typeStubs()}
	for _, module := range Modules {
		files[module.Name+".lua"] = moduleStub(module)
	}
	return files
}

func typeStubs() string {
	var out strings.Builder
	out.WriteString("---@meta _\n")
	for _, alias := range Aliases {
		out.WriteString("\n")
		writeDoc(&out, alias.Doc)
		fmt.Fprintf(&out, "---@alias %s %s\n", alias.Name, alias.Type)
	}
	for _, shape := range Shapes {
		writeClass(&out, shape.Name, shape.Doc)
		for _, field := range shape.Fields {
			writeField(&out, field.Name, field.Type, field.Doc)
		}
	}
	for _, object := range Objects {
		writeClass(&out, object.Class, "")
		writeMembers(&out, object.Members)
	}
	for _, declaration := range Declarations {
		writeClass(&out, declaration.Class(), "")
		for _, field := range declaration.Fields {
			name := field.Name
			if !strings.HasPrefix(field.Doc, "Required") {
				name += "?"
			}
			writeField(&out, name, field.Type, field.Doc)
		}
		if declaration.Items != "" {
			writeField(&out, "[integer]", declaration.Items, "")
		}
	}
	for _, widget := range Widgets {
		writeClass(&out, widget.class()+": Node", "")
		seen := map[string]bool{}
		fields := widget.Props
		if widget.Kind == InputWidget {
			fields = append(append([]Field{}, fields...), InputProps...)
		}
		for _, field := range fields {
			// Node declares the keys every widget takes.
			if seen[field.Name] || field.Name == "disabled" {
				continue
			}
			seen[field.Name] = true
			writeField(&out, field.Name+"?", field.Type, field.Doc)
		}
		item := "any"
		if widget.Kind == ContainerWidget {
			item = "Child"
		}
		writeField(&out, "[integer]", item, "")
	}
	return out.String()
}

func moduleStub(module Module) string {
	var out strings.Builder
	fmt.Fprintf(&out, "---@meta %s\n", module.Name)
	class := module.Name + "_module"
	writeClass(&out, class, "")
	members := module.Members
	if module.Name == "ui" {
		listed := map[string]bool{}
		for _, member := range members {
			listed[member.Name] = true
		}
		members = append([]Member{}, members...)
		for _, widget := range Widgets {
			if listed[widget.Name] {
				continue
			}
			argument := "props: " + widget.class()
			if widget.Kind == LeafWidget {
				argument = "props?: " + widget.class() + "|Text"
			}
			members = append(members, Member{Name: widget.Name, Type: "fun(" + argument + "): Node"})
		}
	}
	writeMembers(&out, members)
	fmt.Fprintf(&out, "local %s = {}\n\nreturn %s\n", module.Name, module.Name)
	return out.String()
}

func (w Widget) class() string {
	var name strings.Builder
	for _, word := range strings.Split(w.Name, "_") {
		name.WriteString(strings.ToUpper(word[:1]) + word[1:])
	}
	return name.String() + "Props"
}

// writeMembers writes one field per member. Members with a dotted name
// become one table field.
func writeMembers(out *strings.Builder, members []Member) {
	nested := map[string][]string{}
	for _, member := range members {
		if parent, name, ok := strings.Cut(member.Name, "."); ok {
			nested[parent] = append(nested[parent], fmt.Sprintf("%s: (%s)", name, member.Type))
		}
	}
	for _, member := range members {
		parent, _, ok := strings.Cut(member.Name, ".")
		if !ok {
			writeField(out, member.Name, member.Type, member.Doc)
			continue
		}
		if fields := nested[parent]; fields != nil {
			writeField(out, parent, "{ "+strings.Join(fields, ", ")+" }", "")
			delete(nested, parent)
		}
	}
}

func writeClass(out *strings.Builder, name, doc string) {
	out.WriteString("\n")
	writeDoc(out, doc)
	fmt.Fprintf(out, "---@class %s\n", name)
}

func writeField(out *strings.Builder, name, kind, doc string) {
	writeDoc(out, doc)
	fmt.Fprintf(out, "---@field %s %s\n", name, kind)
}

func writeDoc(out *strings.Builder, doc string) {
	if doc == "" {
		return
	}
	for _, line := range strings.Split(doc, "\n") {
		out.WriteString("--- " + line + "\n")
	}
}
