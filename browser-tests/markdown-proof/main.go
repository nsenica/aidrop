// The browser suite uses this fixture-only bridge to pass real browser
// candidates to the same Go validator a later service adapter can call.
package main

import (
	"encoding/json"
	"fmt"
	"os"

	"aidrop/internal/mdview"
)

type request struct {
	Revision mdview.RevisionRef
	Source   string
	Rendered *mdview.RenderedSelection
	Exact    *mdview.SourceSelection
}

func validate(input request) (any, error) {
	source := []byte(input.Source)
	if input.Exact != nil {
		return mdview.ValidateSource(input.Revision, source, *input.Exact)
	}
	projection, err := mdview.BuildProjection(input.Revision, source)
	if err != nil {
		return nil, err
	}
	if input.Rendered != nil {
		return projection.ValidateRendered(*input.Rendered)
	}
	return projection.Manifest(), nil
}

func main() {
	var input request
	if err := json.NewDecoder(os.Stdin).Decode(&input); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	result, err := validate(input)
	if err != nil {
		result = map[string]string{"reason": err.Error()}
	}
	if err := json.NewEncoder(os.Stdout).Encode(result); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
