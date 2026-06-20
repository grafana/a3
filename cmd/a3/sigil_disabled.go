//go:build !a3sigil

package main

import (
	"fmt"

	"github.com/grafana/a3/pkg/a3"
)

func newSigilRunHandler(cfg sigilRuntimeConfig) (a3.RunHandler, sigilShutdownFunc, error) {
	if !cfg.Enabled {
		return nil, nil, nil
	}
	return nil, nil, fmt.Errorf("a3 was built without Sigil support; rebuild with -tags a3sigil")
}
