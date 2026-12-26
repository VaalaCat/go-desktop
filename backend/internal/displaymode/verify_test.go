package displaymode

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestConfirmSettling(t *testing.T) {
	count := 0
	err := Confirm(context.Background(), "desired", "prior", func(context.Context) (string, error) {
		count++
		if count > 1 {
			return "desired", nil
		}
		return "prior", nil
	}, func(context.Context) error { t.Fatal("unexpected rollback"); return nil })
	if err != nil {
		t.Fatal(err)
	}
}
func TestConfirmCancelAndRollback(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Millisecond)
	defer cancel()
	mode := "other"
	restoreCount := 0
	err := Confirm(ctx, "desired", "prior", func(context.Context) (string, error) { return mode, nil }, func(c context.Context) error {
		if c.Err() != nil {
			t.Fatal(c.Err())
		}
		restoreCount++
		mode = "prior"
		return nil
	})
	if !errors.Is(err, context.DeadlineExceeded) || restoreCount != 1 || !strings.Contains(err.Error(), "previous mode restored") {
		t.Fatal(err, restoreCount)
	}
}
func TestConfirmUnverifiedRollback(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	// Identity disappeared; no mutation on an unrelated replacement target.
	err := Confirm(ctx, "desired", "prior", func(context.Context) (string, error) { return "", errors.New("identity changed") }, func(context.Context) error { return errors.New("identity changed") })
	if err == nil || strings.Contains(err.Error(), "previous mode restored") || !strings.Contains(err.Error(), "rollback failed") {
		t.Fatal(err)
	}
}
