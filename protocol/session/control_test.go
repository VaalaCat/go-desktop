package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"testing"

	godesktop "github.com/VaalaCat/go-desktop"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/protocol/rfb"
)

func TestDescribeError(t *testing.T) {
	for _, tc := range []struct {
		err  error
		code string
	}{
		{desktop.ErrCursorUnavailable, "cursor-unavailable"},
		{rfb.ErrAuthentication, "auth-failed"},
		{rfb.ErrSecurity, "security-negotiation"},
		{rfb.ErrNativeVideoRequired, "native-video-required"},
		{ErrUntrusted, "untrusted"},
		{ErrProtocol, "protocol"},
		{ErrUnsupported, "unsupported"},
		{desktop.ErrUnsupportedTarget, "unsupported"},
		{desktop.ErrStaleInputGeometry, "digitizer-stale"},
		{desktop.ErrInvalidContact, "digitizer-invalid"},
		{ErrFileUnauthorized, "file_unauthorized"},
		{ErrFileStale, "file_stale"},
		{ErrFileBusy, "file_busy"},
		{ErrFileLimit, "file_limit"},
		{ErrFileIO, "file_io"},
		{ErrFileIncomplete, "file_incomplete"},
		{ErrSemanticStale, "semantic-stale"},
		{ErrSemanticDenied, "semantic-denied"},
		{ErrSemanticUnavailable, "semantic-unavailable"},
		{io.EOF, "closed"},
		{io.ErrClosedPipe, "closed"},
		{ErrClosed, "closed"},
		{context.Canceled, "aborted"},
		{context.DeadlineExceeded, "timeout"},
		{desktop.ErrControlBusy, "control-busy"},
		{desktop.ErrPermissionRequired, "permission-denied"},
		{godesktop.ErrPermission, "permission-denied"},
		{godesktop.ErrInvalidInput, "invalid-argument"},
		{desktop.ErrInvalidClipboard, "invalid-argument"},
		{errors.New("unknown"), "failed"},
	} {
		t.Run(tc.err.Error(), func(t *testing.T) {
			local := fmt.Errorf("operation: %w", tc.err)
			if got := DescribeError(local); got.Code != tc.code || got.Message != local.Error() {
				t.Fatalf("local error = %+v", got)
			}
			var remote remoteFailure
			if err := json.Unmarshal(failureBody(local), &remote); err != nil {
				t.Fatal(err)
			}
			if got := DescribeError(fmt.Errorf("reply: %w", &remote)); got.Code != tc.code || got.Message != local.Error() {
				t.Fatalf("remote error = %+v", got)
			}
			if tc.err == desktop.ErrCursorUnavailable && (!errors.Is(&remote, tc.err) || errors.Is(&remote, ErrUnsupported)) {
				t.Fatal("remote cursor unavailability must not be reduced to unsupported")
			}
		})
	}
}
