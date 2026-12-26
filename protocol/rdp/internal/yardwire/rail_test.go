package rdp

import (
	"github.com/VaalaCat/go-desktop/protocol/rdp/rail"
	"testing"
)

func TestPublishedAliasPolicy(t *testing.T) {
	for _, tc := range []struct {
		req        rail.ExecuteRequest
		used, want bool
	}{
		{rail.ExecuteRequest{ExeOrFile: "||fixture"}, false, true},
		{rail.ExecuteRequest{ExeOrFile: "||fixture", Flags: 8}, false, true},
		{rail.ExecuteRequest{ExeOrFile: "||fixture"}, true, false},
		{rail.ExecuteRequest{ExeOrFile: "||other"}, false, false},
		{rail.ExecuteRequest{ExeOrFile: "C:\\Program.exe"}, false, false},
		{rail.ExecuteRequest{ExeOrFile: "||fixture", Arguments: "--other"}, false, false},
		{rail.ExecuteRequest{ExeOrFile: "||fixture", WorkingDir: "path"}, false, false},
		{rail.ExecuteRequest{ExeOrFile: "||fixture", Flags: 4}, false, false},
		{rail.ExecuteRequest{ExeOrFile: "||fixture", Flags: 0x10}, false, false},
	} {
		if got := permitsPublishedAlias("||fixture", tc.used, tc.req); got != tc.want {
			t.Errorf("%#v got %v", tc, got)
		}
	}
}
