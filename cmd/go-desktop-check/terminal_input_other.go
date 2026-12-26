//go:build ios || android || (!darwin && !linux && !windows)

package main

import (
	"context"
	"errors"
)

func prepareRawInput() (func(), error) { return nil, errors.New("native raw terminal unavailable") }
func waitInput(context.Context) error  { return errors.New("native terminal unavailable") }
