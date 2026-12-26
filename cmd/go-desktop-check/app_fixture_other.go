//go:build (!linux && !darwin && !windows) || android || ios

package main

import "errors"

func ownedAppFixture(title, color string) error { return errors.New("owned app fixture unsupported") }
func foregroundWitness() (string, bool)         { return "", false }
