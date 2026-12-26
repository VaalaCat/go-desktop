//go:build !embedweb

package cli

import "io/fs"

func embeddedWebFS() (fs.FS, bool) { return nil, false }
