Pinned gen2brain/rdp v0.1.2 root wire package (Apache-2.0). Original
copyright and LICENSE retained. Subpackages remain upstream imports.
go-desktop-local modifications: bounded validated clipboard receive before
image decoding, including DIB normalization. This internal package is
not a new public API; rebase or remove when upstream exposes a safe
predecode hook.
