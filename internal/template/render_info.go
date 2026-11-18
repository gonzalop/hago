package template

// RenderInfo is what a render depended on (helpers/template/render_info.py).
type RenderInfo struct {
	// HasTime is set when the render read the clock: it changes with time.
	HasTime bool
}
