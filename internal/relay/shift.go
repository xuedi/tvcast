package relay

import (
	"bytes"
	"encoding/binary"
	"io"
	"strconv"
	"strings"
)

// Segments can reach VLC with their timestamps moved, in place, so lengths, byte ranges and
// seeking stay as they are: in MPEG-TS the PTS and DTS of each PES header and the PCR, in packed
// audio (AAC after an ID3 tag) the ID3 PRIV transportStreamTimestamp.
//
// A web video's move later by Shift. YouTube's HLS starts at 0 (the first frame's DTS is 0, with
// no PCR in the stream), and VLC on Android derives its clock a little before the first DTS:
// below zero, where it aborts. Apple's own segmenter starts streams at 10 s for the same reason.
//
// A FileFin transcode's move earlier, to the playlist's time. ffmpeg's MPEG-TS muxer starts the
// PCR at 0.7 s and the PES timestamps at 1.4 s, while the playlist counts from 0. VLC shows a
// subtitle file's cues on the stream's timestamps but hands them over by the playlist's time, so
// on such a stream every cue comes up to 1.4 s late and ends on time. Moved like ffmpeg's
// -muxdelay 0 would have written them, both clocks agree. (A stream that already starts at 0 is
// left alone.)
const Shift = 10 * 90000 // 10 s at 90 kHz

const (
	tsPacket = 188
	ts33     = 1 << 33
	maxID3   = 64 << 10 // a longer leading ID3 tag is passed as it is
)

var id3Owner = []byte("com.apple.streaming.transportStreamTimestamp\x00")

type shiftMode int

const (
	modeUnknown shiftMode = iota
	modeTS
	modeID3
	modePass
)

// shifter writes a segment's bytes to w with the PES timestamps (and ID3's) moved by pes and the
// PCR by pcr, in 90 kHz ticks. start is the offset of the first byte in the whole segment (a 206's
// Content-Range), as packets align to it.
type shifter struct {
	w        io.Writer
	start    int64
	pes, pcr int64
	mode     shiftMode
	lead     int // TS: bytes still to pass before the first whole packet
	pending  []byte
}

func newShifter(w io.Writer, start, pes, pcr int64) *shifter {
	return &shifter{w: w, start: start, pes: pes, pcr: pcr}
}

func (s *shifter) Write(p []byte) (int, error) {
	s.pending = append(s.pending, p...)
	if err := s.process(false); err != nil {
		return 0, err
	}
	return len(p), nil
}

// Flush passes what is still held (a short last packet, a segment too short to tell).
func (s *shifter) Flush() error { return s.process(true) }

func (s *shifter) emit(n int) error {
	if n <= 0 {
		return nil
	}
	_, err := s.w.Write(s.pending[:n])
	s.pending = s.pending[n:]
	return err
}

func (s *shifter) process(final bool) error {
	if s.mode == modeUnknown {
		s.detect(final)
		if s.mode == modeUnknown {
			if final {
				return s.emit(len(s.pending))
			}
			return nil
		}
	}
	switch s.mode {
	case modeTS:
		if s.lead > 0 {
			n := min(s.lead, len(s.pending))
			s.lead -= n
			if err := s.emit(n); err != nil {
				return err
			}
		}
		n := len(s.pending) / tsPacket * tsPacket
		for o := 0; o < n; o += tsPacket {
			shiftTSPacket(s.pending[o:o+tsPacket], s.pes, s.pcr)
		}
		if err := s.emit(n); err != nil {
			return err
		}
	case modeID3:
		if len(s.pending) < 10 && !final {
			return nil
		}
		size := id3Size(s.pending)
		if size < 0 || size > maxID3 {
			s.mode = modePass
			break
		}
		if len(s.pending) < size {
			if final {
				s.mode = modePass
				break
			}
			return nil
		}
		shiftID3(s.pending[:size], s.pes)
		s.mode = modePass
		if err := s.emit(size); err != nil {
			return err
		}
	}
	if s.mode == modePass || final {
		return s.emit(len(s.pending))
	}
	return nil
}

// detect tells TS (a sync byte at every packet start) from packed audio (an ID3 tag at the very
// start) from anything else, which passes unchanged.
func (s *shifter) detect(final bool) {
	if s.start == 0 && len(s.pending) >= 3 && string(s.pending[:3]) == "ID3" {
		s.mode = modeID3
		return
	}
	lead := int((tsPacket - s.start%tsPacket) % tsPacket)
	need := lead + tsPacket + 1 // two sync bytes, a packet apart
	if len(s.pending) < need {
		if final {
			s.mode = modePass
		}
		return
	}
	if s.pending[lead] == 0x47 && s.pending[lead+tsPacket] == 0x47 {
		s.mode, s.lead = modeTS, lead
		return
	}
	s.mode = modePass
}

// add33 moves a 33-bit timestamp by d, wrapping as the clock does.
func add33(v uint64, d int64) uint64 {
	return uint64(((int64(v)+d)%ts33 + ts33) % ts33)
}

// shiftTSPacket moves the PCR (by pcr) and a starting PES header's PTS and DTS (by pes) of one packet.
func shiftTSPacket(p []byte, pes, pcr int64) {
	if p[0] != 0x47 {
		return
	}
	afc := (p[3] >> 4) & 3
	o := 4
	if afc == 2 || afc == 3 {
		l := int(p[4])
		if l > 0 && 5+l <= tsPacket && p[5]&0x10 != 0 && l >= 7 { // PCR flag
			base := uint64(p[6])<<25 | uint64(p[7])<<17 | uint64(p[8])<<9 | uint64(p[9])<<1 | uint64(p[10])>>7
			base = add33(base, pcr)
			p[6], p[7], p[8], p[9] = byte(base>>25), byte(base>>17), byte(base>>9), byte(base>>1)
			p[10] = p[10]&0x7f | byte(base&1)<<7
		}
		o = 5 + l
	}
	if afc == 0 || afc == 2 || p[1]&0x40 == 0 || o+14 > tsPacket {
		return
	}
	pl := p[o:]
	if pl[0] != 0 || pl[1] != 0 || pl[2] != 1 || !pesHasHeader(pl[3]) || pl[6]&0xc0 != 0x80 {
		return
	}
	flags := pl[7] >> 6
	if flags&2 != 0 {
		shiftPESTime(pl[9:14], pes)
	}
	if flags == 3 && len(pl) >= 19 {
		shiftPESTime(pl[14:19], pes)
	}
}

// tsStart is the earliest PES timestamp (PTS or DTS) and the earliest PCR in the whole TS packets
// b starts with, in 90 kHz ticks; ok is false without either.
func tsStart(b []byte) (pes, pcr int64, ok bool) {
	pes, pcr = -1, -1
	for o := 0; o+tsPacket <= len(b); o += tsPacket {
		p := b[o : o+tsPacket]
		if p[0] != 0x47 {
			return 0, 0, false
		}
		afc := (p[3] >> 4) & 3
		i := 4
		if afc == 2 || afc == 3 {
			l := int(p[4])
			if l > 0 && 5+l <= tsPacket && p[5]&0x10 != 0 && l >= 7 {
				v := int64(p[6])<<25 | int64(p[7])<<17 | int64(p[8])<<9 | int64(p[9])<<1 | int64(p[10])>>7
				if pcr < 0 || v < pcr {
					pcr = v
				}
			}
			i = 5 + l
		}
		if afc == 0 || afc == 2 || p[1]&0x40 == 0 || i+14 > tsPacket {
			continue
		}
		pl := p[i:]
		if pl[0] != 0 || pl[1] != 0 || pl[2] != 1 || !pesHasHeader(pl[3]) || pl[6]&0xc0 != 0x80 {
			continue
		}
		flags := pl[7] >> 6
		for _, at := range []int{9, 14} {
			if (at == 9 && flags&2 != 0) || (at == 14 && flags == 3 && len(pl) >= 19) {
				if v := int64(pesTimeOf(pl[at : at+5])); pes < 0 || v < pes {
					pes = v
				}
			}
		}
	}
	return pes, pcr, pes >= 0 && pcr >= 0
}

// pesTimeOf reads a 33-bit PTS or DTS as the PES header packs it in 5 bytes.
func pesTimeOf(b []byte) uint64 {
	return uint64(b[0]>>1&7)<<30 | uint64(b[1])<<22 | uint64(b[2]>>1)<<15 | uint64(b[3])<<7 | uint64(b[4]>>1)
}

// pesHasHeader: the stream id carries the optional PES header (not padding, private 2, ECM...).
func pesHasHeader(id byte) bool {
	switch id {
	case 0xbc, 0xbe, 0xbf, 0xf0, 0xf1, 0xf2, 0xf8, 0xff:
		return false
	}
	return true
}

// shiftPESTime moves a 33-bit PTS or DTS as the PES header packs it in 5 bytes, marker bits kept.
func shiftPESTime(b []byte, d int64) {
	v := add33(pesTimeOf(b), d)
	b[0] = b[0]&0xf1 | byte(v>>29)&0x0e
	b[1] = byte(v >> 22)
	b[2] = b[2]&0x01 | byte(v>>14)&0xfe
	b[3] = byte(v >> 7)
	b[4] = b[4]&0x01 | byte(v<<1)&0xfe
}

// id3Size is the whole length of the ID3v2 tag b starts with, or -1 for none (or under 10 bytes).
func id3Size(b []byte) int {
	if len(b) < 10 || string(b[:3]) != "ID3" {
		return -1
	}
	n := int(b[6]&0x7f)<<21 | int(b[7]&0x7f)<<14 | int(b[8]&0x7f)<<7 | int(b[9]&0x7f)
	if b[5]&0x10 != 0 { // a footer
		n += 10
	}
	return 10 + n
}

// shiftID3 moves the transportStreamTimestamp of the PRIV frames in an ID3 tag by d.
func shiftID3(tag []byte, d int64) {
	for i := 0; ; {
		j := bytes.Index(tag[i:], id3Owner)
		if j < 0 {
			return
		}
		at := i + j + len(id3Owner)
		if at+8 > len(tag) {
			return
		}
		v := binary.BigEndian.Uint64(tag[at:]) & (ts33 - 1)
		binary.BigEndian.PutUint64(tag[at:], add33(v, d))
		i = at + 8
	}
}

// rangeStart is the first byte's offset from a 206's Content-Range ("bytes 100-199/1000").
func rangeStart(cr string) (int64, bool) {
	rest, ok := strings.CutPrefix(strings.TrimSpace(cr), "bytes ")
	if !ok {
		return 0, false
	}
	first, _, ok := strings.Cut(rest, "-")
	if !ok {
		return 0, false
	}
	n, err := strconv.ParseInt(strings.TrimSpace(first), 10, 64)
	return n, err == nil && n >= 0
}
