package speech

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"sort"
	"sync"

	gomp3 "github.com/hajimehoshi/go-mp3"
)

const (
	mp3OverlapRingSecs  = 6
	mp3SeekPreroll      = 2
	mp3FastSeekMinBytes = 32 * 1024
	mp3CBRProbeFrames   = 12
)

type mp3FrameEntry struct {
	offset, startSample int64
	samples, size       int32
}

type mp3ProbeMeta struct {
	firstFrameOffset                      int64
	mpeg1, hasXingTOC, isCBR              bool
	sampleRate, channels, samplesPerFrame int
	xingTOC                               [100]byte
	totalFrames, totalBytes, vbriStep     int64
	vbriOffsets                           []int64
	cbrBitrateKbps                        int
}

func (m *mp3ProbeMeta) matches(h mpegFrameHeader) bool {
	return h.sampleRate == m.sampleRate && h.mpeg1 == m.mpeg1
}

func (m *mp3ProbeMeta) estimateByteOffset(targetSrc, fileTotalSize int64) (int64, float64, bool) {
	if targetSrc <= 0 || m.sampleRate <= 0 || m.samplesPerFrame <= 0 {
		return m.firstFrameOffset, 0, false
	}
	tf := float64(targetSrc) / float64(m.samplesPerFrame)
	if m.isCBR && m.cbrBitrateKbps > 0 {
		avg := float64(m.samplesPerFrame) / 8.0 * float64(m.cbrBitrateKbps) * 1000.0 / float64(m.sampleRate)
		return m.firstFrameOffset + int64(math.Round(tf*avg)), avg, true
	}
	if len(m.vbriOffsets) >= 2 && m.vbriStep > 0 {
		fIdx := tf / float64(m.vbriStep)
		if idx := int(fIdx); idx >= len(m.vbriOffsets)-1 {
			last := m.vbriOffsets[len(m.vbriOffsets)-1]
			return last, float64(last-m.firstFrameOffset) / max(1.0, float64((len(m.vbriOffsets)-1)*int(m.vbriStep))), true
		} else {
			o0, o1 := m.vbriOffsets[idx], m.vbriOffsets[idx+1]
			return o0 + int64(math.Round((fIdx-float64(idx))*float64(o1-o0))), max(float64(o1-o0)/float64(m.vbriStep), 64), true
		}
	}
	if m.hasXingTOC && m.totalFrames > 0 {
		audioBytes := m.totalBytes
		if audioBytes <= 0 && fileTotalSize > m.firstFrameOffset {
			audioBytes = fileTotalSize - m.firstFrameOffset
		}
		if audioBytes <= 0 {
			return 0, 0, false
		}
		pct, fa := (tf/float64(m.totalFrames))*100.0, 256.0
		if pct <= 0 {
			fa = float64(m.xingTOC[0])
		} else if pct < 100 {
			idx, fb := int(pct), 256.0
			if idx < 99 {
				fb = float64(m.xingTOC[idx+1])
			}
			fa = float64(m.xingTOC[idx]) + (pct-float64(idx))*(fb-float64(m.xingTOC[idx]))
		}
		return m.firstFrameOffset + int64(math.Round((fa/256.0)*float64(audioBytes))), max(float64(audioBytes)/float64(m.totalFrames), 64), true
	}
	return 0, 0, false
}

type remoteMP3Decoder struct {
	hr                             *httpRangeReader
	meta                           mp3ProbeMeta
	frames                         []mp3FrameEntry
	indexedByteEnd, indexedSamples int64
	indexComplete                  bool
	streamMu                       sync.Mutex
	stream                         *httpMediaStream
	frameStrm                      *mp3FrameStream
	dec                            *gomp3.Decoder
	rs                             *monoResampler
	sess                           windowSession
	pcmScratch                     []byte
}

func looksLikeMP3Probe(b []byte) bool {
	if len(b) < 4 || string(b[:4]) == "RIFF" || string(b[:4]) == "OggS" || string(b[:4]) == "fLaC" || (len(b) >= 8 && string(b[4:8]) == "ftyp") {
		return false
	}
	if string(b[:3]) == "ID3" {
		return true
	}
	_, _, ok := findMPEGFrameSync(b[:min(len(b), 4096)], 0)
	return ok
}

func openRemoteMP3Decoder(ctx context.Context, hr *httpRangeReader) (*remoteMP3Decoder, error) {
	meta, err := probeRemoteMP3(ctx, hr)
	if err != nil {
		return nil, err
	}
	return &remoteMP3Decoder{
		hr: hr, meta: meta, indexedByteEnd: meta.firstFrameOffset,
		sess: newWindowSession(mp3OverlapRingSecs, 5), pcmScratch: make([]byte, 32*1024),
	}, nil
}

func readFromHR(ctx context.Context, hr *httpRangeReader, head []byte, off int64, dst []byte) (int, error) {
	if off+int64(len(dst)) <= int64(len(head)) {
		return copy(dst, head[off:]), nil
	}
	hr.setContext(ctx)
	if _, err := hr.Seek(off, io.SeekStart); err != nil {
		return 0, err
	}
	n, err := io.ReadFull(hr, dst)
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return n, ctxErr(ctx, nil)
	}
	return n, ctxErr(ctx, err)
}

func probeRemoteMP3(ctx context.Context, hr *httpRangeReader) (mp3ProbeMeta, error) {
	hr.setContext(ctx)
	head := hr.initialBytes()
	if len(head) < 4 {
		return mp3ProbeMeta{}, errors.New("short MP3 header")
	}
	var audioStart int64
	for range 4 {
		var h [10]byte
		n, err := readFromHR(ctx, hr, head, audioStart, h[:])
		if err != nil {
			return mp3ProbeMeta{}, err
		}
		if n < 10 || string(h[:3]) != "ID3" || (h[6]|h[7]|h[8]|h[9])&0x80 != 0 {
			break
		}
		next := audioStart + 10 + (int64(h[6])<<21 | int64(h[7])<<14 | int64(h[8])<<7 | int64(h[9]))
		if h[5]&0x10 != 0 {
			next += 10
		}
		if next <= audioStart {
			break
		}
		audioStart = next
	}

	var scanBuf []byte
	if audioStart < int64(len(head)) {
		scanBuf = head[audioStart:]
	}
	if len(scanBuf) < 16*1024 {
		buf := make([]byte, 32*1024)
		n, err := readFromHR(ctx, hr, nil, audioStart, buf)
		if err != nil {
			return mp3ProbeMeta{}, err
		}
		scanBuf = buf[:n]
	}

	off, hdr, ok := findMPEGFrameSync(scanBuf, 0)
	if !ok {
		return mp3ProbeMeta{}, errors.New("no valid MPEG Layer III frame found")
	}
	meta := mp3ProbeMeta{
		firstFrameOffset: audioStart + int64(off), mpeg1: hdr.mpeg1,
		sampleRate: hdr.sampleRate, channels: hdr.channels, samplesPerFrame: hdr.samplesPerFrame,
	}
	scanPos, frameEnd := off, off+hdr.frameSize
	if frameEnd <= len(scanBuf) && parseXingOrVBRI(scanBuf[off:frameEnd], hdr, &meta) {
		meta.firstFrameOffset += int64(hdr.frameSize)
		scanPos = frameEnd
		if frameEnd+4 <= len(scanBuf) {
			if nh, nok := parseMPEGHeader(scanBuf[frameEnd:]); nok && meta.matches(nh) {
				hdr, meta.channels, meta.samplesPerFrame = nh, nh.channels, nh.samplesPerFrame
			}
		}
	}
	if !meta.hasXingTOC && len(meta.vbriOffsets) == 0 {
		pos, count, br := scanPos, 0, hdr.bitrateKbps
		for pos+4 <= len(scanBuf) && count < mp3CBRProbeFrames {
			h, ok := parseMPEGHeader(scanBuf[pos:])
			if !ok || !meta.matches(h) {
				break
			}
			if h.bitrateKbps != br {
				meta.isCBR, count = false, -1
				break
			}
			count++
			pos += h.frameSize
		}
		if count >= mp3CBRProbeFrames || (meta.isCBR && count >= 1) {
			meta.isCBR, meta.cbrBitrateKbps = true, br
		}
	}
	if meta.isCBR && meta.cbrBitrateKbps == 0 {
		meta.cbrBitrateKbps = hdr.bitrateKbps
	}
	return meta, nil
}

func parseXingOrVBRI(frame []byte, hdr mpegFrameHeader, meta *mp3ProbeMeta) bool {
	xingOff := 4 + hdr.sideInfoSize
	if hdr.hasCRC {
		xingOff += 2
	}
	if xingOff+8 <= len(frame) {
		if tag := string(frame[xingOff : xingOff+4]); tag == "Xing" || tag == "Info" {
			if tag == "Info" {
				meta.isCBR = true
			}
			flags, p := binary.BigEndian.Uint32(frame[xingOff+4:xingOff+8]), xingOff+8
			if flags&0x01 != 0 && p+4 <= len(frame) {
				meta.totalFrames, p = int64(binary.BigEndian.Uint32(frame[p:p+4])), p+4
			}
			if flags&0x02 != 0 && p+4 <= len(frame) {
				meta.totalBytes, p = int64(binary.BigEndian.Uint32(frame[p:p+4])), p+4
			}
			if flags&0x04 != 0 && p+100 <= len(frame) {
				copy(meta.xingTOC[:], frame[p:p+100])
				meta.hasXingTOC = true
			}
			return true
		}
	}
	if len(frame) >= 62 && string(frame[36:40]) == "VBRI" {
		meta.totalBytes, meta.totalFrames = int64(binary.BigEndian.Uint32(frame[46:50])), int64(binary.BigEndian.Uint32(frame[50:54]))
		num, scale := int(binary.BigEndian.Uint16(frame[54:56])), int64(binary.BigEndian.Uint16(frame[56:58]))
		eb, step := int(binary.BigEndian.Uint16(frame[58:60])), int64(binary.BigEndian.Uint16(frame[60:62]))
		if num > 0 && step > 0 && eb >= 1 && eb <= 4 && 62+num*eb <= len(frame) {
			offsets := make([]int64, num+1)
			cum := meta.firstFrameOffset + int64(hdr.frameSize)
			offsets[0] = cum
			p := 62
			for i := range num {
				var v int64
				for range eb {
					v = (v << 8) | int64(frame[p])
					p++
				}
				cum += v * scale
				offsets[i+1] = cum
			}
			meta.vbriOffsets, meta.vbriStep = offsets, step
		}
		return true
	}
	return false
}

func (d *remoteMP3Decoder) abortActiveStream() {
	d.streamMu.Lock()
	st := d.stream
	d.streamMu.Unlock()
	if st != nil {
		st.Abort()
	}
}

func (d *remoteMP3Decoder) setStream(st *httpMediaStream) {
	d.streamMu.Lock()
	d.stream = st
	d.streamMu.Unlock()
}

func (d *remoteMP3Decoder) closeStream() {
	d.streamMu.Lock()
	st := d.stream
	d.stream = nil
	d.streamMu.Unlock()
	if st != nil {
		_ = st.Close()
	}
	d.frameStrm, d.dec, d.rs, d.sess.cursorValid, d.sess.cursorEOF = nil, nil, nil, false, false
}

func (d *remoteMP3Decoder) failStream(ctx context.Context, err error) error {
	d.closeStream()
	return ctxErr(ctx, err)
}

func (d *remoteMP3Decoder) Close() error {
	d.closeStream()
	if d.hr != nil {
		return d.hr.Close()
	}
	return nil
}

func (d *remoteMP3Decoder) recordFrame(offset int64, hdr mpegFrameHeader) (int, mp3FrameEntry) {
	if offset >= d.indexedByteEnd {
		entry := mp3FrameEntry{offset, d.indexedSamples, int32(hdr.samplesPerFrame), int32(hdr.frameSize)}
		d.frames = append(d.frames, entry)
		d.indexedByteEnd, d.indexedSamples = offset+int64(hdr.frameSize), d.indexedSamples+int64(hdr.samplesPerFrame)
		return len(d.frames) - 1, entry
	}
	if i := sort.Search(len(d.frames), func(i int) bool { return d.frames[i].offset >= offset }); i < len(d.frames) && d.frames[i].offset == offset {
		return i, d.frames[i]
	}
	return -1, mp3FrameEntry{offset: offset, samples: int32(hdr.samplesPerFrame), size: int32(hdr.frameSize)}
}

func (d *remoteMP3Decoder) DecodeWindow(ctx context.Context, startMs, durationMs int64) (*DecodedChunk, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if durationMs <= 0 || durationMs > maxWindowDecodeMs || startMs < 0 {
		return nil, errors.New("invalid audio window")
	}
	d.hr.setContext(ctx)
	d.hr.clearLastErr()
	if d.stream != nil {
		d.stream.SetContext(ctx)
	}
	defer context.AfterFunc(ctx, d.abortActiveStream)()

	targetSrc := int64(math.Round(float64(startMs*targetSampleRate/1000) * float64(d.meta.sampleRate) / float64(targetSampleRate)))
	if d.indexComplete && targetSrc >= d.indexedSamples {
		return newMemoryPCMChunk(startMs, nil, true)
	}
	return d.sess.decode(ctx, startMs, durationMs,
		func(wantStart int64) error { return d.seekStream(ctx, wantStart, targetSrc) },
		func(outBuf []float32) ([]float32, bool, error) {
			n, rerr := recoverCall("mp3 decoder read", func() (int, error) { return d.dec.Read(d.pcmScratch) })
			if tErr := d.frameStrm.transportErr(); tErr != nil {
				return outBuf, false, d.failStream(ctx, tErr)
			}
			if n > 0 {
				outBuf = d.rs.pushStereoS16LE(outBuf, d.pcmScratch[:n-(n%4)])
			}
			if rerr == io.EOF {
				return d.rs.flush(outBuf), true, nil
			}
			if rerr != nil {
				return outBuf, false, d.failStream(ctx, rerr)
			}
			return outBuf, false, nil
		},
	)
}

func (d *remoteMP3Decoder) seekStream(ctx context.Context, wantStart, targetSrc int64) error {
	if wantStart == 0 && len(d.frames) == 0 && !d.indexComplete {
		return d.openDecoderAt(ctx, d.meta.firstFrameOffset, nil, 0, 0, true, true)
	}
	if targetSrc < d.indexedSamples && len(d.frames) > 0 {
		idx := max(0, sort.Search(len(d.frames), func(i int) bool { return d.frames[i].startSample > targetSrc })-1)
		seekIdx := max(0, idx-mp3SeekPreroll)
		return d.openDecoderAt(ctx, d.frames[seekIdx].offset, nil, targetSrc-d.frames[seekIdx].startSample, wantStart, true, true)
	}
	if d.indexComplete {
		d.closeStream()
		d.sess.setCursor(wantStart, true)
		return nil
	}
	if d.hr.supportsRange {
		if estOff, avg, ok := d.meta.estimateByteOffset(targetSrc, d.hr.totalSize); ok && estOff > d.indexedByteEnd+mp3FastSeekMinBytes {
			prerollBytes := int64(math.Ceil(float64(mp3SeekPreroll) * avg))
			seekOff := max(d.meta.firstFrameOffset, estOff-prerollBytes)
			if d.hr.totalSize > 0 && seekOff >= d.hr.totalSize {
				d.closeStream()
				d.sess.setCursor(wantStart, true)
				return nil
			}
			skipSrc := int64(mp3SeekPreroll * d.meta.samplesPerFrame)
			if estOff-d.meta.firstFrameOffset < prerollBytes {
				skipSrc = int64(math.Round(float64(estOff-seekOff) / max(avg, 1.0) * float64(d.meta.samplesPerFrame)))
			}
			return d.openDecoderAt(ctx, seekOff, nil, skipSrc, wantStart, false, false)
		}
	}

	var fs *mp3FrameStream
	var st *httpMediaStream
	if d.frameStrm != nil && d.frameStrm.contiguous && d.frameStrm.err == nil && !d.frameStrm.eof && d.frameStrm.streamPos == d.indexedByteEnd {
		fs, st = d.frameStrm, d.stream
		d.dec, d.rs, d.sess.cursorValid, d.sess.cursorEOF, fs.pending = nil, nil, false, false, nil
		st.SetContext(ctx)
	} else {
		d.closeStream()
		var err error
		if st, err = d.hr.openRangeStream(ctx, d.indexedByteEnd); err != nil {
			return err
		}
		d.setStream(st)
		fs = newMP3FrameStream(d, st, d.indexedByteEnd, true, true)
		d.frameStrm = fs
	}

	type scannedFrame struct {
		idx int
		raw []byte
	}
	var tail []scannedFrame
	targetIdx := -1
	for {
		if err := ctx.Err(); err != nil {
			return d.failStream(ctx, err)
		}
		idx, entry, rawView, err := fs.nextFrame()
		if err != nil {
			if errors.Is(err, io.EOF) {
				if serr := fs.transportErr(); serr != nil {
					return d.failStream(ctx, serr)
				}
				d.indexComplete = true
				d.closeStream()
				d.sess.setCursor(wantStart, true)
				return nil
			}
			return d.failStream(ctx, err)
		}
		if entry.startSample+int64(entry.samples)*(mp3SeekPreroll+2) > targetSrc {
			tail = append(tail, scannedFrame{idx, append([]byte(nil), rawView...)})
			if len(tail) > mp3SeekPreroll+1 {
				tail = tail[len(tail)-(mp3SeekPreroll+1):]
			}
		}
		if entry.startSample+int64(entry.samples) > targetSrc {
			targetIdx = idx
			break
		}
	}
	seekIdx := max(0, targetIdx-mp3SeekPreroll)
	skipSrc := targetSrc - d.frames[seekIdx].startSample
	if len(tail) > 0 && tail[0].idx <= seekIdx {
		var preloaded []byte
		for _, sf := range tail {
			if sf.idx >= seekIdx {
				preloaded = append(preloaded, sf.raw...)
			}
		}
		return d.initDecoderOnStream(ctx, st, fs, preloaded, skipSrc, wantStart)
	}
	return d.openDecoderAt(ctx, d.frames[seekIdx].offset, nil, skipSrc, wantStart, true, true)
}

func (d *remoteMP3Decoder) openDecoderAt(ctx context.Context, byteOffset int64, preloaded []byte, skipSrc, wantStart int64, atBoundary, contiguous bool) error {
	d.closeStream()
	st, err := d.hr.openRangeStream(ctx, byteOffset)
	if err != nil {
		return ctxErr(ctx, err)
	}
	d.setStream(st)
	fs := newMP3FrameStream(d, st, byteOffset, atBoundary, contiguous)
	d.frameStrm = fs
	return d.initDecoderOnStream(ctx, st, fs, preloaded, skipSrc, wantStart)
}

func (d *remoteMP3Decoder) initDecoderOnStream(ctx context.Context, st *httpMediaStream, fs *mp3FrameStream, preloaded []byte, skipSrc, wantStart int64) error {
	fs.pending = preloaded
	dec, err := recoverCall("mp3 decoder init", func() (*gomp3.Decoder, error) { return gomp3.NewDecoder(fs) })
	if err != nil {
		tErr := fs.transportErr()
		d.closeStream()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if tErr != nil {
			return tErr
		}
		if errors.Is(err, io.EOF) {
			if fs.contiguous {
				d.indexComplete = true
			}
			d.sess.setCursor(wantStart, true)
			return nil
		}
		return err
	}
	rs, err := newMonoResampler(dec.SampleRate(), 2)
	if err != nil {
		d.closeStream()
		return err
	}
	d.setStream(st)
	d.frameStrm, d.dec, d.rs = fs, dec, rs
	d.sess.setCursor(wantStart, false)

	for remBytes := skipSrc * 4; remBytes > 0; {
		if err := ctx.Err(); err != nil {
			return d.failStream(ctx, err)
		}
		n, rerr := recoverCall("mp3 decoder read", func() (int, error) { return d.dec.Read(d.pcmScratch[:min(remBytes, int64(len(d.pcmScratch)))]) })
		if tErr := d.frameStrm.transportErr(); tErr != nil {
			return d.failStream(ctx, tErr)
		}
		remBytes -= int64(n)
		if rerr == io.EOF {
			d.sess.cursorEOF = true
			break
		}
		if rerr != nil {
			return d.failStream(ctx, rerr)
		}
	}
	return nil
}

type mp3FrameStream struct {
	owner                       *remoteMP3Decoder
	stream                      *httpMediaStream
	streamPos                   int64
	buf, readTmp, pending, fBuf []byte
	bufPos                      int
	atBoundary, contiguous, eof bool
	err                         error
}

func newMP3FrameStream(owner *remoteMP3Decoder, stream *httpMediaStream, startOffset int64, atBoundary, contiguous bool) *mp3FrameStream {
	return &mp3FrameStream{owner: owner, stream: stream, streamPos: startOffset, atBoundary: atBoundary, contiguous: contiguous, readTmp: make([]byte, 16*1024)}
}

func (s *mp3FrameStream) transportErr() error {
	if s == nil {
		return nil
	}
	if s.err != nil {
		return s.err
	}
	if s.stream != nil {
		return s.stream.Err()
	}
	return nil
}

func (s *mp3FrameStream) avail() int { return len(s.buf) - s.bufPos }

func (s *mp3FrameStream) fill(need int) error {
	if s.err != nil || s.avail() >= need || s.eof {
		return s.err
	}
	if s.bufPos > 0 {
		s.buf, s.bufPos = s.buf[:copy(s.buf, s.buf[s.bufPos:])], 0
	}
	for s.avail() < need && !s.eof {
		n, err := s.stream.Read(s.readTmp)
		if n > 0 {
			s.buf = append(s.buf, s.readTmp[:n]...)
		}
		if err == io.EOF {
			if serr := s.stream.Err(); serr != nil {
				s.err = serr
				return serr
			}
			s.eof = true
		} else if err != nil {
			s.err = err
			return err
		}
	}
	return nil
}

func (s *mp3FrameStream) nextFrame() (int, mp3FrameEntry, []byte, error) {
	for {
		if err := s.fill(4); err != nil {
			return -1, mp3FrameEntry{}, nil, err
		}
		if s.avail() < 4 {
			return -1, mp3FrameEntry{}, nil, io.EOF
		}
		hdr, ok := parseMPEGHeader(s.buf[s.bufPos:])
		if !ok || !s.owner.meta.matches(hdr) {
			s.bufPos++
			s.streamPos++
			s.atBoundary = false
			continue
		}
		want := hdr.frameSize
		if !s.atBoundary {
			want += 4
		}
		if err := s.fill(want); err != nil {
			return -1, mp3FrameEntry{}, nil, err
		}
		if s.avail() < hdr.frameSize {
			return -1, mp3FrameEntry{}, nil, io.EOF
		}
		if !s.atBoundary && s.avail() >= hdr.frameSize+4 {
			if nh, nok := parseMPEGHeader(s.buf[s.bufPos+hdr.frameSize:]); !nok || !s.owner.meta.matches(nh) {
				s.bufPos++
				s.streamPos++
				continue
			}
		} else if !s.atBoundary && s.avail() >= 3 && string(s.buf[s.bufPos:s.bufPos+3]) == "TAG" {
			return -1, mp3FrameEntry{}, nil, io.EOF
		}
		frameOff, raw := s.streamPos, s.buf[s.bufPos:s.bufPos+hdr.frameSize]
		s.bufPos += hdr.frameSize
		s.streamPos += int64(hdr.frameSize)
		s.atBoundary = true
		if s.contiguous {
			idx, entry := s.owner.recordFrame(frameOff, hdr)
			return idx, entry, raw, nil
		}
		return -1, mp3FrameEntry{offset: frameOff, samples: int32(hdr.samplesPerFrame), size: int32(hdr.frameSize)}, raw, nil
	}
}

func (s *mp3FrameStream) Read(p []byte) (int, error) {
	if len(p) == 0 || s.err != nil {
		return 0, s.err
	}
	written := 0
	if len(s.pending) > 0 {
		n := copy(p, s.pending)
		s.pending, written = s.pending[n:], n
		if written == len(p) {
			return written, nil
		}
	}
	for written < len(p) {
		if written > 0 {
			if s.avail() < 4 {
				break
			}
			hdr, ok := parseMPEGHeader(s.buf[s.bufPos:])
			if !ok || !s.owner.meta.matches(hdr) || s.avail() < hdr.frameSize || hdr.frameSize > len(p)-written {
				break
			}
		}
		_, _, raw, err := s.nextFrame()
		if err != nil {
			if written > 0 {
				return written, nil
			}
			if errors.Is(err, io.EOF) {
				if serr := s.transportErr(); serr != nil {
					s.err = serr
					return 0, serr
				}
				if s.contiguous {
					s.owner.indexComplete = true
				}
				return 0, io.EOF
			}
			s.err = err
			return 0, err
		}
		if len(raw) <= len(p)-written {
			written += copy(p[written:], raw)
		} else {
			n := copy(p[written:], raw)
			s.fBuf = append(s.fBuf[:0], raw[n:]...)
			s.pending = s.fBuf
			return written + n, nil
		}
	}
	return written, nil
}

type mpegFrameHeader struct {
	mpeg1, hasCRC                                                               bool
	bitrateKbps, sampleRate, channels, samplesPerFrame, frameSize, sideInfoSize int
}

var (
	mpeg1L3Bitrates = [16]int{0, 32, 40, 48, 56, 64, 80, 96, 112, 128, 160, 192, 224, 256, 320, 0}
	mpeg2L3Bitrates = [16]int{0, 8, 16, 24, 32, 40, 48, 56, 64, 80, 96, 112, 128, 144, 160, 0}
	mpegRates       = [4][4]int{0: {11025, 12000, 8000, 0}, 2: {22050, 24000, 16000, 0}, 3: {44100, 48000, 32000, 0}}
)

func parseMPEGHeader(b []byte) (mpegFrameHeader, bool) {
	if len(b) < 4 || b[0] != 0xff || (b[1]&0xe0) != 0xe0 {
		return mpegFrameHeader{}, false
	}
	verBits, brIdx, srIdx := (b[1]>>3)&0x03, (b[2]>>4)&0x0f, (b[2]>>2)&0x03
	if verBits == 1 || ((b[1]>>1)&0x03) != 1 || brIdx == 0 || brIdx == 15 || srIdx == 3 {
		return mpegFrameHeader{}, false
	}
	channels := 2
	if (b[3]>>6)&0x03 == 3 {
		channels = 1
	}
	mpeg1, sr := verBits == 3, mpegRates[verBits][srIdx]
	br, spf, side := mpeg2L3Bitrates[brIdx], 576, 17
	if mpeg1 {
		br, spf, side = mpeg1L3Bitrates[brIdx], 1152, 32
	}
	if channels == 1 {
		if mpeg1 {
			side = 17
		} else {
			side = 9
		}
	}
	frameSize := (spf/8)*br*1000/sr + int((b[2]>>1)&0x01)
	if br == 0 || sr == 0 || frameSize < 24 {
		return mpegFrameHeader{}, false
	}
	return mpegFrameHeader{mpeg1, (b[1] & 0x01) == 0, br, sr, channels, spf, frameSize, side}, true
}

func findMPEGFrameSync(b []byte, from int) (int, mpegFrameHeader, bool) {
	for i := from; i+4 <= len(b); i++ {
		h1, ok := parseMPEGHeader(b[i:])
		if !ok {
			continue
		}
		next := i + h1.frameSize
		if next+4 > len(b) {
			if i == from && next <= len(b) {
				return i, h1, true
			}
			continue
		}
		if h2, ok2 := parseMPEGHeader(b[next:]); ok2 && h2.sampleRate == h1.sampleRate && h2.mpeg1 == h1.mpeg1 {
			return i, h1, true
		}
	}
	return 0, mpegFrameHeader{}, false
}
