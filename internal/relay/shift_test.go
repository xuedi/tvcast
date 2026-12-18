package relay

import (
	"bytes"
	"encoding/binary"
	"testing"
)

func putPESTime(b []byte, prefix byte, v uint64) {
	b[0] = prefix<<4 | byte(v>>29)&0x0e | 1
	b[1] = byte(v >> 22)
	b[2] = byte(v>>14)&0xfe | 1
	b[3] = byte(v >> 7)
	b[4] = byte(v<<1)&0xfe | 1
}

func pesTime(b []byte) uint64 {
	return uint64(b[0]>>1&7)<<30 | uint64(b[1])<<22 | uint64(b[2]>>1)<<15 | uint64(b[3])<<7 | uint64(b[4]>>1)
}

// tsPES is a packet that starts a video PES with PTS and DTS, and with pcr >= 0 a PCR.
func tsPES(pts, dts uint64, pcr int64) []byte {
	p := bytes.Repeat([]byte{0xff}, tsPacket)
	p[0], p[1], p[2] = 0x47, 0x41, 0x00 // payload unit start, pid 256
	o := 4
	if pcr >= 0 {
		p[3] = 0x30 // adaptation field and payload
		p[4], p[5] = 7, 0x10
		b := uint64(pcr)
		p[6], p[7], p[8], p[9], p[10], p[11] = byte(b>>25), byte(b>>17), byte(b>>9), byte(b>>1), byte(b&1)<<7|0x7e, 0
		o = 12
	} else {
		p[3] = 0x10
	}
	pl := p[o:]
	copy(pl, []byte{0, 0, 1, 0xe0, 0, 0, 0x80, 0xc0, 10})
	putPESTime(pl[9:], 3, pts)
	putPESTime(pl[14:], 1, dts)
	return p
}

func pcrOf(p []byte) uint64 {
	return uint64(p[6])<<25 | uint64(p[7])<<17 | uint64(p[8])<<9 | uint64(p[9])<<1 | uint64(p[10])>>7
}

func shifted(in []byte, start int64, chunk int) []byte {
	var out bytes.Buffer
	s := newShifter(&out, start, Shift, Shift)
	for i := 0; i < len(in); i += chunk {
		s.Write(in[i:min(i+chunk, len(in))])
	}
	s.Flush()
	return out.Bytes()
}

func TestShiftTS(t *testing.T) {
	plain := bytes.Repeat([]byte{0x47, 0x01, 0x00, 0x11}, tsPacket/4) // a packet without a PES start
	in := append(append(tsPES(3000, 0, 0), plain...), tsPES(ts33-1000, ts33-4000, ts33-5000)...)
	in = append(in, 0x47, 0x01) // a short tail passes as it is
	for _, chunk := range []int{1, 7, 188, 4096} {
		out := shifted(in, 0, chunk)
		if len(out) != len(in) {
			t.Fatalf("chunk %d: %d bytes of %d", chunk, len(out), len(in))
		}
		a, b := out[:tsPacket], out[2*tsPacket:3*tsPacket]
		pa, pb := a[12:], b[12:]
		if pesTime(pa[9:]) != 3000+Shift || pesTime(pa[14:]) != Shift || pcrOf(a) != Shift {
			t.Errorf("chunk %d: pts %d dts %d pcr %d", chunk, pesTime(pa[9:]), pesTime(pa[14:]), pcrOf(a))
		}
		if pesTime(pb[9:]) != Shift-1000 || pesTime(pb[14:]) != Shift-4000 || pcrOf(b) != Shift-5000 { // wrapped
			t.Errorf("chunk %d: wrap pts %d dts %d pcr %d", chunk, pesTime(pb[9:]), pesTime(pb[14:]), pcrOf(b))
		}
		if pa[9]>>4 != 3 || pa[14]>>4 != 1 || pa[9]&1 != 1 || pa[11]&1 != 1 || pa[13]&1 != 1 || a[10]&0x7e != 0x7e {
			t.Errorf("chunk %d: prefix or marker bits changed", chunk)
		}
		if !bytes.Equal(out[tsPacket:2*tsPacket], plain) || !bytes.Equal(out[3*tsPacket:], in[3*tsPacket:]) {
			t.Errorf("chunk %d: bytes changed that hold no timestamp", chunk)
		}
	}
	// a range from byte 100: the packet cut at its start passes, the next is shifted
	out := shifted(in[100:], 100, 64)
	if !bytes.Equal(out[:88], in[100:188]) || pesTime(out[88:][tsPacket+12+9:]) != Shift-1000 {
		t.Error("ranged copy")
	}
}

func TestShiftID3(t *testing.T) {
	frame := append(append([]byte("PRIV\x00\x00\x00\x35\x00\x00"), id3Owner...), make([]byte, 8)...)
	binary.BigEndian.PutUint64(frame[len(frame)-8:], 90)
	tag := append([]byte{'I', 'D', '3', 4, 0, 0, 0, 0, 0, byte(len(frame))}, frame...)
	adts := []byte{0xff, 0xf1, 0x50, 0x80, 1, 2, 3}
	in := append(append([]byte{}, tag...), adts...)
	for _, chunk := range []int{1, 5, 4096} {
		out := shifted(in, 0, chunk)
		if got := binary.BigEndian.Uint64(out[len(tag)-8:]); got != 90+Shift || len(out) != len(in) {
			t.Errorf("chunk %d: timestamp %d, %d bytes", chunk, got, len(out))
		}
		if !bytes.Equal(out[:len(tag)-8], in[:len(tag)-8]) || !bytes.Equal(out[len(tag):], adts) {
			t.Errorf("chunk %d: other bytes changed", chunk)
		}
	}
}

func TestShiftPassesOtherData(t *testing.T) {
	for _, in := range [][]byte{[]byte("TS"), []byte("#EXTM3U\n"), bytes.Repeat([]byte("x"), 1000), {0x47}} {
		if out := shifted(in, 0, 3); !bytes.Equal(out, in) {
			t.Errorf("%q became %q", in, out)
		}
	}
	if n, ok := rangeStart("bytes 100-199/1000"); !ok || n != 100 {
		t.Errorf("rangeStart %d %v", n, ok)
	}
	if _, ok := rangeStart("bytes */1000"); ok {
		t.Error("rangeStart took an unsatisfied range")
	}
}

func TestShiftToPlaylistTime(t *testing.T) {
	in := tsPES(126000, 120000, 63000)                                           // ffmpeg's start: PCR 0.7 s, DTS 1.33 s, PTS 1.4 s
	in = append(in, bytes.Repeat([]byte{0x47, 0x01, 0x00, 0x11}, tsPacket/4)...) // TS is told by two packets
	pes, pcr, ok := tsStart(in)
	if !ok || pes != 120000 || pcr != 63000 {
		t.Fatalf("tsStart = %d %d %v", pes, pcr, ok)
	}
	out := func() []byte {
		var b bytes.Buffer
		s := newShifter(&b, 0, -120000, -63000)
		s.Write(in)
		s.Flush()
		return b.Bytes()
	}()
	pl := out[12:]
	if pesTime(pl[9:]) != 6000 || pesTime(pl[14:]) != 0 || pcrOf(out) != 0 {
		t.Errorf("pts %d dts %d pcr %d", pesTime(pl[9:]), pesTime(pl[14:]), pcrOf(out))
	}
	if _, _, ok := tsStart([]byte("not a transport stream, not at all, and long enough to be a packet of 188 bytes........................................................................................................")); ok {
		t.Error("tsStart read something from text")
	}
}
