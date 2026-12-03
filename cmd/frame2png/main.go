package main

import (
	"fmt"
	"image"
	"image/png"
	"os"
)

func main() {
	if len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "usage: frame2png input.rgba output.png")
		os.Exit(2)
	}
	pixels, err := os.ReadFile(os.Args[1])
	if err != nil {
		fail(err)
	}
	const width, height, scale = 160, 120, 2
	if len(pixels) != width*height*4 {
		fail(fmt.Errorf("expected %d RGBA bytes, got %d", width*height*4, len(pixels)))
	}
	src := &image.NRGBA{Pix: pixels, Stride: width * 4, Rect: image.Rect(0, 0, width, height)}
	dst := image.NewNRGBA(image.Rect(0, 0, width*scale, height*scale))
	for y := 0; y < height*scale; y++ {
		for x := 0; x < width*scale; x++ {
			dst.SetNRGBA(x, y, src.NRGBAAt(x/scale, y/scale))
		}
	}
	file, err := os.Create(os.Args[2])
	if err != nil {
		fail(err)
	}
	if err := png.Encode(file, dst); err != nil {
		_ = file.Close()
		fail(err)
	}
	if err := file.Close(); err != nil {
		fail(err)
	}
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, err)
	os.Exit(1)
}
