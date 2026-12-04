package main

// Picture measures for the photo series (standard library only).
//
// ffmpeg decodes the stream to raw YUV 4:2:0 (yuv4mpegpipe, full range); each
// picture's luma is reduced to a small gray picture (thumbW×thumbH) on which
// the sharpness is measured, and the chosen pictures are encoded to JPEG here.

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"io"
	"strconv"
	"strings"
)

// Scoring size: the same for every stream (720p and the intercom's 640x360).
const (
	thumbW = 320
	thumbH = 180
)

// photoQuality: JPEG quality of the series (close to ffmpeg's -q:v 3).
const photoQuality = 90

// grayThumb reduces a luma plane (w×h, stride) to thumbW×thumbH by box averaging.
func grayThumb(y []byte, w, h, stride int) []byte {
	g := make([]byte, thumbW*thumbH)
	for ty := 0; ty < thumbH; ty++ {
		y0, y1 := ty*h/thumbH, (ty+1)*h/thumbH
		if y1 <= y0 {
			y1 = y0 + 1
		}
		for tx := 0; tx < thumbW; tx++ {
			x0, x1 := tx*w/thumbW, (tx+1)*w/thumbW
			if x1 <= x0 {
				x1 = x0 + 1
			}
			sum, n := 0, 0
			for yy := y0; yy < y1 && yy < h; yy++ {
				row := y[yy*stride:]
				for xx := x0; xx < x1 && xx < w; xx++ {
					sum += int(row[xx])
					n++
				}
			}
			if n > 0 {
				g[ty*thumbW+tx] = byte(sum / n)
			}
		}
	}
	return g
}

// sharpness is the variance of the 3×3 Laplacian of a gray picture: motion
// blur and compression blocks lower it, a flat picture gives 0.
func sharpness(g []byte, w, h int) float64 {
	if w < 3 || h < 3 {
		return 0
	}
	var sum, sum2 float64
	n := 0
	for y := 1; y < h-1; y++ {
		for x := 1; x < w-1; x++ {
			i := y*w + x
			l := float64(4*int(g[i]) - int(g[i-1]) - int(g[i+1]) - int(g[i-w]) - int(g[i+w]))
			sum += l
			sum2 += l * l
			n++
		}
	}
	mean := sum / float64(n)
	return sum2/float64(n) - mean*mean
}

// y4mReader reads ffmpeg's yuv4mpegpipe output (4:2:0 only).
type y4mReader struct {
	r    *bufio.Reader
	w, h int
	buf  []byte
}

func newY4MReader(r *bufio.Reader) (*y4mReader, error) {
	line, err := r.ReadString('\n')
	if err != nil {
		return nil, err
	}
	f := strings.Fields(line)
	if len(f) == 0 || f[0] != "YUV4MPEG2" {
		return nil, fmt.Errorf("not a yuv4mpeg stream: %.40q", line)
	}
	y := &y4mReader{r: r}
	for _, p := range f[1:] {
		switch p[0] {
		case 'W':
			y.w, _ = strconv.Atoi(p[1:])
		case 'H':
			y.h, _ = strconv.Atoi(p[1:])
		case 'C':
			if !strings.HasPrefix(p, "C420") {
				return nil, fmt.Errorf("yuv4mpeg colorspace %s, want 4:2:0", p)
			}
		}
	}
	if y.w <= 0 || y.h <= 0 || y.w%2 != 0 || y.h%2 != 0 {
		return nil, fmt.Errorf("yuv4mpeg size %dx%d", y.w, y.h)
	}
	y.buf = make([]byte, y.w*y.h*3/2)
	return y, nil
}

// next returns the next picture (Y, then Cb, then Cr planes). The slice is
// reused by the following call.
func (y *y4mReader) next() ([]byte, error) {
	line, err := y.r.ReadSlice('\n')
	if err != nil {
		return nil, err
	}
	if !bytes.HasPrefix(line, []byte("FRAME")) {
		return nil, errors.New("yuv4mpeg: FRAME expected")
	}
	if _, err := io.ReadFull(y.r, y.buf); err != nil {
		return nil, err
	}
	return y.buf, nil
}

// encodeYUV420 encodes a full-range YUV 4:2:0 picture (as read by y4mReader) to JPEG.
func encodeYUV420(frame []byte, w, h int) ([]byte, error) {
	ys, cs := w*h, w*h/4
	if len(frame) < ys+2*cs {
		return nil, errors.New("short picture")
	}
	img := &image.YCbCr{
		Y: frame[:ys], Cb: frame[ys : ys+cs], Cr: frame[ys+cs : ys+2*cs],
		YStride: w, CStride: w / 2,
		SubsampleRatio: image.YCbCrSubsampleRatio420,
		Rect:           image.Rect(0, 0, w, h),
	}
	var b bytes.Buffer
	if err := jpeg.Encode(&b, img, &jpeg.Options{Quality: photoQuality}); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}
