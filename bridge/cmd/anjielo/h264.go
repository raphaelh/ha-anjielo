package main

// h264AnnexB converts an H.264 RTP payload (RFC 6184) to Annex-B NAL units,
// each with its own start code. Handles single NAL units (1-23), STAP-A (24,
// split into its units) and FU-A (28, reassembled in fu). Empty NAL units are
// dropped.
func h264AnnexB(p []byte, fu *[]byte) [][]byte {
	if len(p) < 1 {
		return nil
	}
	sc := []byte{0x00, 0x00, 0x00, 0x01}
	nal := func(b []byte) []byte { return append(append(make([]byte, 0, 4+len(b)), sc...), b...) }
	t := p[0] & 0x1f
	switch {
	case t >= 1 && t <= 23:
		return [][]byte{nal(p)}
	case t == 24: // STAP-A
		var out [][]byte
		i := 1
		for i+2 <= len(p) {
			sz := int(p[i])<<8 | int(p[i+1])
			i += 2
			if sz == 0 || i+sz > len(p) {
				break
			}
			out = append(out, nal(p[i:i+sz]))
			i += sz
		}
		return out
	case t == 28: // FU-A
		if len(p) < 2 {
			return nil
		}
		fuHeader := p[1]
		nalHeader := (p[0] & 0xe0) | (fuHeader & 0x1f)
		if fuHeader&0x80 != 0 { // start
			*fu = append([]byte{}, sc...)
			*fu = append(*fu, nalHeader)
		}
		if len(*fu) == 0 {
			return nil
		}
		*fu = append(*fu, p[2:]...)
		if fuHeader&0x40 != 0 { // end
			out := *fu
			*fu = nil
			return [][]byte{out}
		}
		return nil
	default:
		return nil
	}
}
