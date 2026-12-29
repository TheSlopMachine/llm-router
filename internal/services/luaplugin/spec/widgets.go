package spec

// WidgetKind says how a widget takes its content.
type WidgetKind string

const (
	// ContainerWidget holds other nodes.
	ContainerWidget WidgetKind = "container"
	// LeafWidget holds text, data or nothing.
	LeafWidget WidgetKind = "leaf"
	// InputWidget is bound to view state and also takes InputProps.
	InputWidget WidgetKind = "input"
)

// Widget is one builder of the ui module.
type Widget struct {
	Name  string
	Kind  WidgetKind
	Props []Field
}

// InputProps are the props every input widget takes besides its own.
var InputProps = []Field{
	{Name: "bind", Type: "string"},
	{Name: "label", Type: "Text"},
	{Name: "hint", Type: "Text"},
	{Name: "required", Type: "boolean"},
	{Name: "on_change", Type: "any"},
	{Name: "disabled", Type: "boolean"},
}

// Widgets lists every widget in the catalog.
var Widgets = []Widget{
	{Name: "vstack", Kind: ContainerWidget, Props: []Field{
		{Name: "gap", Type: "string"},
		{Name: "align", Type: "string"},
		{Name: "wrap", Type: "boolean"},
		{Name: "padding", Type: "string"},
		{Name: "grow", Type: "boolean"},
	}},
	{Name: "hstack", Kind: ContainerWidget, Props: []Field{
		{Name: "gap", Type: "string"},
		{Name: "align", Type: "string"},
		{Name: "wrap", Type: "boolean"},
		{Name: "padding", Type: "string"},
	}},
	{Name: "form", Kind: ContainerWidget},
	{Name: "modal", Kind: ContainerWidget, Props: []Field{
		{Name: "title", Type: "Text"},
		{Name: "subtitle", Type: "Text"},
		{Name: "size", Type: "string"},
		{Name: "stepper", Type: "{ current: integer, labels: Text[] }"},
		{Name: "on_close", Type: "any"},
	}},
	{Name: "header", Kind: LeafWidget, Props: []Field{
		{Name: "title", Type: "Text"},
		{Name: "subtitle", Type: "Text"},
		{Name: "actions", Type: "Node[]"},
	}},
	{Name: "grid", Kind: ContainerWidget, Props: []Field{
		{Name: "columns", Type: "integer"},
		{Name: "min", Type: "string"},
		{Name: "gap", Type: "string"},
	}},
	{Name: "section", Kind: ContainerWidget, Props: []Field{
		{Name: "title", Type: "Text"},
		{Name: "subtitle", Type: "Text"},
		{Name: "actions", Type: "Node[]"},
		{Name: "grow", Type: "boolean"},
	}},
	{Name: "card", Kind: ContainerWidget, Props: []Field{
		{Name: "title", Type: "Text"},
		{Name: "subtitle", Type: "Text"},
		{Name: "tint", Type: "string"},
	}},
	{Name: "tabs", Kind: ContainerWidget, Props: []Field{
		{Name: "bind", Type: "string"},
		{Name: "grow", Type: "boolean"},
	}},
	{Name: "tab", Kind: ContainerWidget, Props: []Field{
		{Name: "title", Type: "Text"},
		{Name: "icon", Type: "string"},
		{Name: "badge", Type: "string|number"},
	}},
	{Name: "scroll", Kind: ContainerWidget, Props: []Field{
		{Name: "height", Type: "string|integer"},
	}},
	{Name: "divider", Kind: LeafWidget},
	{Name: "spacer", Kind: LeafWidget, Props: []Field{
		{Name: "size", Type: "string"},
		{Name: "grow", Type: "boolean"},
	}},
	{Name: "text", Kind: LeafWidget, Props: []Field{
		{Name: "style", Type: "string"},
		{Name: "tint", Type: "string"},
	}},
	{Name: "badge", Kind: LeafWidget, Props: []Field{
		{Name: "tint", Type: "string"},
		{Name: "icon", Type: "string"},
	}},
	{Name: "modalities", Kind: LeafWidget, Props: []Field{
		{Name: "input", Type: "string[]"},
		{Name: "output", Type: "string[]"},
	}},
	{Name: "status", Kind: LeafWidget, Props: []Field{
		{Name: "value", Type: "string"},
	}},
	{Name: "icon", Kind: LeafWidget, Props: []Field{
		{Name: "tint", Type: "string"},
	}},
	{Name: "image", Kind: LeafWidget, Props: []Field{
		{Name: "src", Type: "string"},
		{Name: "alt", Type: "string"},
		{Name: "width", Type: "integer"},
		{Name: "height", Type: "string|integer"},
	}},
	{Name: "code", Kind: LeafWidget, Props: []Field{
		{Name: "language", Type: "string"},
		{Name: "copy", Type: "boolean"},
		{Name: "label", Type: "Text"},
		{Name: "wrap", Type: "boolean"},
	}},
	{Name: "banner", Kind: LeafWidget, Props: []Field{
		{Name: "tint", Type: "string"},
		{Name: "title", Type: "Text"},
	}},
	{Name: "progress", Kind: LeafWidget, Props: []Field{
		{Name: "value", Type: "number"},
		{Name: "max", Type: "number"},
	}},
	{Name: "meter", Kind: LeafWidget, Props: []Field{
		{Name: "value", Type: "number"},
		{Name: "max", Type: "number"},
		{Name: "label", Type: "Text"},
		{Name: "tint", Type: "string"},
	}},
	{Name: "stat", Kind: LeafWidget, Props: []Field{
		{Name: "label", Type: "Text"},
		{Name: "value", Type: "any"},
		{Name: "unit", Type: "string"},
		{Name: "trend", Type: "string"},
	}},
	{Name: "time", Kind: LeafWidget, Props: []Field{
		{Name: "at", Type: "any"},
		{Name: "style", Type: "string"},
	}},
	{Name: "link", Kind: LeafWidget, Props: []Field{
		{Name: "url", Type: "string"},
		{Name: "style", Type: "string"},
		{Name: "external", Type: "boolean"},
	}},
	{Name: "qr", Kind: LeafWidget, Props: []Field{
		{Name: "value", Type: "string"},
		{Name: "size", Type: "integer"},
	}},
	{Name: "markdown", Kind: LeafWidget},
	{Name: "button", Kind: LeafWidget, Props: []Field{
		{Name: "style", Type: "string"},
		{Name: "tint", Type: "string"},
		{Name: "icon", Type: "string"},
		{Name: "filled", Type: "boolean"},
		{Name: "on_click", Type: "any"},
		{Name: "confirm", Type: "string|table"},
		{Name: "busy", Type: "boolean"},
	}},
	{Name: "menu", Kind: LeafWidget, Props: []Field{
		{Name: "icon", Type: "string"},
		{Name: "text", Type: "Text"},
	}},
	{Name: "copy", Kind: LeafWidget, Props: []Field{
		{Name: "value", Type: "string"},
	}},
	{Name: "table", Kind: LeafWidget, Props: []Field{
		{Name: "key", Type: "string"},
		{Name: "rows", Type: "table[]|string"},
		{Name: "row_key", Type: "string"},
		{Name: "search", Type: "boolean"},
		{Name: "columns", Type: "table[]"},
		{Name: "empty", Type: "any"},
		{Name: "on_select", Type: "any"},
		{Name: "grow", Type: "boolean"},
	}},
	{Name: "list", Kind: LeafWidget, Props: []Field{
		{Name: "key", Type: "string"},
		{Name: "rows", Type: "table[]|string"},
		{Name: "grow", Type: "boolean"},
	}},
	{Name: "interval", Kind: LeafWidget, Props: []Field{
		{Name: "every", Type: "number|string"},
		{Name: "on_tick", Type: "any"},
		{Name: "immediate", Type: "boolean"},
	}},
	{Name: "timeout", Kind: LeafWidget, Props: []Field{
		{Name: "after", Type: "number|string"},
		{Name: "at", Type: "any"},
		{Name: "on_fire", Type: "any"},
	}},
	{Name: "subscribe", Kind: LeafWidget, Props: []Field{
		{Name: "topic", Type: "string"},
		{Name: "on_event", Type: "any"},
	}},
	{Name: "input", Kind: InputWidget, Props: []Field{
		{Name: "placeholder", Type: "Text"},
		{Name: "multiline", Type: "boolean"},
		{Name: "rows", Type: "integer"},
		{Name: "max_length", Type: "integer"},
		{Name: "pattern", Type: "string"},
		{Name: "kind", Type: "string"},
	}},
	{Name: "number", Kind: InputWidget, Props: []Field{
		{Name: "min", Type: "number"},
		{Name: "max", Type: "number"},
		{Name: "step", Type: "number"},
		{Name: "unit", Type: "string"},
	}},
	{Name: "secret", Kind: InputWidget, Props: []Field{
		{Name: "placeholder", Type: "Text"},
	}},
	{Name: "select", Kind: InputWidget, Props: []Field{
		{Name: "options", Type: "table"},
		{Name: "searchable", Type: "boolean"},
		{Name: "placeholder", Type: "Text"},
	}},
	{Name: "multiselect", Kind: InputWidget, Props: []Field{
		{Name: "options", Type: "table"},
		{Name: "searchable", Type: "boolean"},
		{Name: "max", Type: "number"},
	}},
	{Name: "switch", Kind: InputWidget},
	{Name: "checkbox", Kind: InputWidget},
	{Name: "segmented", Kind: InputWidget, Props: []Field{
		{Name: "options", Type: "table"},
	}},
	{Name: "radio", Kind: InputWidget, Props: []Field{
		{Name: "options", Type: "table"},
	}},
	{Name: "slider", Kind: InputWidget, Props: []Field{
		{Name: "min", Type: "number"},
		{Name: "max", Type: "number"},
		{Name: "step", Type: "number"},
	}},
	{Name: "date", Kind: InputWidget, Props: []Field{
		{Name: "min", Type: "string"},
		{Name: "max", Type: "string"},
	}},
	{Name: "file", Kind: InputWidget, Props: []Field{
		{Name: "accept", Type: "string|string[]"},
		{Name: "max_size", Type: "integer|string"},
	}},
	{Name: "upload", Kind: InputWidget, Props: []Field{
		{Name: "style", Type: "string"},
		{Name: "placeholder", Type: "Text"},
		{Name: "accept", Type: "string|string[]"},
		{Name: "max_size", Type: "integer|string"},
		{Name: "multiple", Type: "boolean"},
		{Name: "target", Type: "{ container: string, port: integer, path: string, authorization?: string|{ env: string } }"},
		{Name: "on_complete", Type: "any"},
	}},
	{Name: "search", Kind: InputWidget, Props: []Field{
		{Name: "placeholder", Type: "Text"},
		{Name: "grow", Type: "boolean"},
	}},
}

// WidgetNames returns the names of the widgets of one kind.
func WidgetNames(kind WidgetKind) []string {
	names := []string{}
	for _, widget := range Widgets {
		if widget.Kind == kind {
			names = append(names, widget.Name)
		}
	}
	return names
}
