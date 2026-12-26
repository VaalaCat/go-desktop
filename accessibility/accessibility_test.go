package accessibility

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestAuthorizationAndLimits(t *testing.T) {
	ctx := context.Background()
	if _, err := OpenATSPI(ctx, ATSPIOptions{}); !errors.Is(err, ErrPermission) {
		t.Fatal(err)
	}
	if _, err := OpenATSPI(ctx, ATSPIOptions{Enable: true, Limits: Limits{MaxNodes: 2049}}); !errors.Is(err, ErrLimit) {
		t.Fatal(err)
	}
	for _, limits := range []Limits{{MaxDepth: -1}, {Timeout: time.Minute}, {ReferenceTTL: time.Hour}, {MaxNodes: -1}} {
		if _, e := limits.normalize(); !errors.Is(e, ErrLimit) {
			t.Fatal(e)
		}
	}
}
