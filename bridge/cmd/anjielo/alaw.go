package main

// G.711 A-law encoding (ITU-T G.711): 16-bit PCM → 8 bits. go2rtc
// re-streams it as is (PCMA) over RTSP and WebRTC, without transcoding.

import (
	"encoding/binary"
	"math"
)

// 13-bit segment end points (reference g711.c, after >>3).
var alawSegEnd = [8]int{0x1F, 0x3F, 0x7F, 0xFF, 0x1FF, 0x3FF, 0x7FF, 0xFFF}

func linearToALaw(sample int16) byte {
	pcm := int(sample) >> 3 // 13 bits
	mask := 0xD5
	if pcm < 0 {
		mask = 0x55
		pcm = -pcm - 1
	}
	seg := 0
	for seg < 8 && pcm > alawSegEnd[seg] {
		seg++
	}
	if seg >= 8 {
		return byte(0x7F ^ mask)
	}
	aval := seg << 4
	if seg < 2 {
		aval |= (pcm >> 1) & 0x0F
	} else {
		aval |= (pcm >> seg) & 0x0F
	}
	return byte(aval ^ mask)
}

// pcmToALaw converts s16le to A-law.
func pcmToALaw(pcm []byte) []byte {
	out := make([]byte, len(pcm)/2)
	for i := range out {
		out[i] = linearToALaw(int16(binary.LittleEndian.Uint16(pcm[2*i:])))
	}
	return out
}

// alawSilence is the A-law value of zero.
const alawSilence = 0xD5

// wavHeaderALaw returns an "endless" A-law 8 kHz mono WAV header (size 0xFFFFFFFF).
func wavHeaderALaw() []byte {
	h := make([]byte, 0, 58)
	le32 := func(v uint32) { h = binary.LittleEndian.AppendUint32(h, v) }
	le16 := func(v uint16) { h = binary.LittleEndian.AppendUint16(h, v) }
	h = append(h, "RIFF"...)
	le32(0xFFFFFFFF)
	h = append(h, "WAVEfmt "...)
	le32(18)   // fmt size
	le16(6)    // WAVE_FORMAT_ALAW
	le16(1)    // mono
	le32(8000) // Hz
	le32(8000) // bytes/s
	le16(1)    // block align
	le16(8)    // bits/sample
	le16(0)    // cbSize
	h = append(h, "data"...)
	le32(0xFFFFFFFF)
	return h
}

// aLawToLinear decodes G.711 A-law to 16-bit PCM.
func aLawToLinear(a byte) int16 {
	a ^= 0x55
	t := int(a&0x0F) << 4
	seg := int(a&0x70) >> 4
	switch seg {
	case 0:
		t += 8
	case 1:
		t += 0x108
	default:
		t += 0x108
		t <<= seg - 1
	}
	if a&0x80 != 0 {
		return int16(t)
	}
	return int16(-t)
}

// gainTable precomputes an A-law → amplified A-law table (soft clipping via
// tanh) for a gain in dB. The door station mic is very quiet (peak ≈ -41 dBFS).
func gainTable(db float64) *[256]byte {
	var t [256]byte
	g := math.Pow(10, db/20)
	for i := 0; i < 256; i++ {
		x := float64(aLawToLinear(byte(i))) * g / 32768
		y := math.Tanh(x) // soft limit, no hard clipping
		t[i] = linearToALaw(int16(y * 32767))
	}
	return &t
}
