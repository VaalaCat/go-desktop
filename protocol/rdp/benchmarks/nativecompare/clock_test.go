//go:build linux

package main

import (
	"errors"
	"os"
	"testing"
	"time"
)

func TestDrainDeadlineClassification(t *testing.T) {
	now := time.Now()
	if clockDrainTimeout(os.ErrDeadlineExceeded, now, now.Add(time.Second)) {
		t.Fatal("early timeout hidden")
	}
	if !clockDrainTimeout(os.ErrDeadlineExceeded, now, now) {
		t.Fatal("normal cutoff rejected")
	}
	if clockDrainTimeout(errors.New("invalid frame"), now, now) {
		t.Fatal("genuine failure hidden")
	}
}
