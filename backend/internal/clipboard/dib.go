package clipboard

import "github.com/VaalaCat/go-desktop/internal/clipbitmap"

func DIBToPNG(data []byte, maxBytes int) ([]byte, error) { return clipbitmap.DIBToPNG(data, maxBytes) }
func PNGToDIBV5(data []byte) ([]byte, error)             { return clipbitmap.PNGToDIBV5(data) }
