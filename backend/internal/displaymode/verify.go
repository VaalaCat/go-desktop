// Package displaymode contains the bounded confirmation/rollback policy shared
// by local native mode setters. It performs no OS-specific actions itself.
package displaymode

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// Confirm verifies a successful native apply. The target identity is checked
// by current and restore. A canceled or unconfirmed mutation must attempt
// independent bounded rollback, and must never claim restoration unless the
// former mode can be read back. There are no background native calls.
func Confirm(ctx context.Context, want, before string, current func(context.Context) (string, error), restore func(context.Context) error) error {
	const budget = 2 * time.Second
	verify := func(ctx context.Context, expected string) error {
		ctx, cancel := context.WithTimeout(ctx, budget)
		defer cancel()
		for {
			if e := ctx.Err(); e != nil {
				return e
			}
			actual, e := current(ctx)
			if e != nil {
				return e
			}
			if actual == expected {
				return nil
			}
			t := time.NewTimer(50 * time.Millisecond)
			select {
			case <-ctx.Done():
				t.Stop()
				return ctx.Err()
			case <-t.C:
			}
		}
	}
	e := verify(ctx, want)
	if e == nil {
		return nil
	}
	rollbackCtx, cancel := context.WithTimeout(context.Background(), budget)
	defer cancel()
	if r := restore(rollbackCtx); r != nil {
		return errors.Join(fmt.Errorf("native display mode verification failed: %w", e), fmt.Errorf("rollback failed: %w", r))
	}
	if r := verify(rollbackCtx, before); r != nil {
		return errors.Join(fmt.Errorf("native display mode verification failed: %w", e), fmt.Errorf("rollback not confirmed: %w", r))
	}
	return fmt.Errorf("native display mode verification failed; previous mode restored: %w", e)
}
