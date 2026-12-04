package main

import (
	"bufio"
	"bytes"
	"fmt"
	"image/jpeg"
	"testing"
)

// checker returns a w×h gray picture of 8×8 squares (sharp edges).
func checker(w, h int) []byte {
	g := make([]byte, w*h)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			if (x/8+y/8)%2 == 0 {
				g[y*w+x] = 200
			} else {
				g[y*w+x] = 50
			}
		}
	}
	return g
}

// boxBlur blurs g with a (2r+1)² box (motion blur stand-in).
func boxBlur(g []byte, w, h, r int) []byte {
	out := make([]byte, len(g))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			sum, n := 0, 0
			for dy := -r; dy <= r; dy++ {
				for dx := -r; dx <= r; dx++ {
					xx, yy := x+dx, y+dy
					if xx >= 0 && xx < w && yy >= 0 && yy < h {
						sum += int(g[yy*w+xx])
						n++
					}
				}
			}
			out[y*w+x] = byte(sum / n)
		}
	}
	return out
}

func TestSharpnessPrefersSharpPicture(t *testing.T) {
	g := checker(320, 180)
	sharp := sharpness(g, 320, 180)
	blurred := sharpness(boxBlur(g, 320, 180, 3), 320, 180)
	if !(sharp > blurred) || blurred <= 0 {
		t.Fatalf("sharp=%.1f blurred=%.1f", sharp, blurred)
	}
	flat := make([]byte, 320*180)
	if s := sharpness(flat, 320, 180); s != 0 {
		t.Fatalf("flat picture sharpness %.1f, want 0", s)
	}
}

// grayThumb reduces a luma plane to the scoring size, whatever its size.
func TestGrayThumb(t *testing.T) {
	for _, sz := range [][2]int{{1280, 720}, {640, 360}} {
		w, h := sz[0], sz[1]
		y := checker(w, h)
		g := grayThumb(y, w, h, w)
		if len(g) != thumbW*thumbH {
			t.Fatalf("%dx%d: thumb %d B, want %d", w, h, len(g), thumbW*thumbH)
		}
		var sum int
		for _, v := range g {
			sum += int(v)
		}
		if avg := sum / len(g); avg < 100 || avg > 150 {
			t.Fatalf("%dx%d: average %d, want ~125", w, h, avg)
		}
	}
}

// y4mStream: ffmpeg's yuv4mpegpipe output (header, then FRAME + planes).
func y4mStream(w, h int, frames ...byte) []byte {
	var b bytes.Buffer
	fmt.Fprintf(&b, "YUV4MPEG2 W%d H%d F25:1 Ip A1:1 C420jpeg XYSCSS=420JPEG XCOLORRANGE=FULL\n", w, h)
	for _, v := range frames {
		b.WriteString("FRAME\n")
		b.Write(bytes.Repeat([]byte{v}, w*h))     // Y
		b.Write(bytes.Repeat([]byte{128}, w*h/2)) // Cb + Cr
	}
	return b.Bytes()
}

func TestY4MReader(t *testing.T) {
	r, err := newY4MReader(bufio.NewReader(bytes.NewReader(y4mStream(64, 36, 10, 20))))
	if err != nil {
		t.Fatal(err)
	}
	if r.w != 64 || r.h != 36 {
		t.Fatalf("size %dx%d", r.w, r.h)
	}
	for _, want := range []byte{10, 20} {
		f, err := r.next()
		if err != nil {
			t.Fatal(err)
		}
		if len(f) != 64*36*3/2 || f[0] != want {
			t.Fatalf("frame %d B, Y=%d, want Y=%d", len(f), f[0], want)
		}
	}
	if _, err := r.next(); err == nil {
		t.Fatal("no error at the end of the stream")
	}
	if _, err := newY4MReader(bufio.NewReader(bytes.NewReader([]byte("YUV4MPEG2 W64 H36 C444\n")))); err == nil {
		t.Fatal("4:4:4 accepted")
	}
}

func TestEncodeYUV420(t *testing.T) {
	w, h := 64, 36
	f := y4mStream(w, h, 90)
	frame := f[bytes.Index(f, []byte("FRAME\n"))+6:]
	b, err := encodeYUV420(frame, w, h)
	if err != nil {
		t.Fatal(err)
	}
	img, err := jpeg.Decode(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	if got := img.Bounds().Size(); got.X != w || got.Y != h {
		t.Fatalf("JPEG %v, want %dx%d", got, w, h)
	}
	if r, _, _, _ := img.At(10, 10).RGBA(); r>>8 < 80 || r>>8 > 100 {
		t.Fatalf("gray level %d, want ~90 (full range kept)", r>>8)
	}
}
