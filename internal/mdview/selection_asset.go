package mdview

import _ "embed"

//go:embed selection.mjs
var selectionJavaScript []byte

// SelectionJavaScript returns the coordinate mapper used by revision-bound
// Markdown previews.
func SelectionJavaScript() []byte {
	return selectionJavaScript
}
