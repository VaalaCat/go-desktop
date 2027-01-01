package session

import "github.com/VaalaCat/go-desktop/desktop"

func scrollFeatures(units desktop.ScrollUnit) Features {
	var f Features
	if units.Has(desktop.ScrollPixels) {
		f |= FeatureScrollPixels
	}
	if units.Has(desktop.ScrollWheel120) {
		f |= FeatureScrollWheel120
	}
	return f
}
func scrollUnits(f Features) desktop.ScrollUnit {
	if !f.Has(FeatureInput) {
		return 0
	}
	var units desktop.ScrollUnit
	if f.Has(FeatureScrollPixels) {
		units |= desktop.ScrollPixels
	}
	if f.Has(FeatureScrollWheel120) {
		units |= desktop.ScrollWheel120
	}
	return units
}
