package main

import (
	"context"
	"errors"
	"flag"
	"image/png"
	"log"
	"os"

	"github.com/VaalaCat/go-desktop"
)

func main() {
	outputPath := flag.String("out", "screenshot.png", "path to the output PNG")
	flag.Parse()

	// 1. 捕获一帧桌面图像。
	img, err := godesktop.Screenshot(context.Background())
	if err != nil {
		log.Fatal(err)
	}

	// 2. 将图像保存为 PNG。
	output, err := os.Create(*outputPath)
	if err != nil {
		log.Fatal(err)
	}
	if err := errors.Join(png.Encode(output, img), output.Close()); err != nil {
		log.Fatal(err)
	}
}
