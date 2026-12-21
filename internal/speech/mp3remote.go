package speech

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"sync"

	gomp3 "github.com/hajimehoshi/go-mp3"
)

const (
	mp3OverlapRingSecs = 6 // retain 6s of 16 kHz output (covers 2s progressive overlap + block overshoot)
	mp3SeekPreroll     = 2 // exact MPEG frames to decode ahead of target for bit-reservoir warmup
)

type mp3FrameEntry struct {
	offset      int64 // byte offset of MPEG frame header in the remote stream
	startSample int64 // cumulative source samples before this frame
	samples     int32 // samplesPerFrame (1152 or 576)
	size        int32 // frame size in bytes
}

type mp3ProbeMeta struct {
	firstFrameOffset int64
	mpeg1            bool
	sampleRate       int
	channels         int
	samplesPerFrame  int
}

// remoteMP3Decoder decodes progressive audio windows from a remote HTTP MP3
// without triggering go-mp3's full-file frame scan. Adjacent progressive
// windows continue on the same open HTTP stream using a 6-second overlap ring;
// frames are indexed on demand as they stream or scan so forward and backward
// seeks land at sample-exact MPEG frame boundaries for CBR, VBR+Xing, and
// VBR-without-TOC files alike.
type remoteMP3Decoder struct {
	dataDir string
	hr      *httpRangeReader
	meta    mp3ProbeMeta

	// On-demand sample-exact MPEG Layer III frame index.
	frames         []mp3FrameEntry
	indexedByteEnd int64
	indexedSamples int64
	indexComplete  bool

	// Active sequential decoding cursor.
	streamMu    sync.Mutex
	stream      mediaStream
	scanner     *mp3FrameScanner
	feeder      *mp3FrameFeeder
	dec         *gomp3.Decoder
	rs          *monoResampler
	ring        *overlapRing
	cursorSamp  int64 // total 16 kHz output samples decoded into ring end
	cursorValid bool
	cursorEOF   bool
	pcmScratch  []byte
	f32Scratch  []float32
}

func looksLikeMP3Probe(b []byte) bool {
	if len(b) < 4 {
		return false
	}
	// Exclude known non-MP3 container signatures immediately so random 0xFF 0xE0
	// payload bytes inside MP4/WAV/Ogg/FLAC are never mistaken for MPEG sync.
	if string(b[:4]) == "RIFF" || string(b[:4]) == "OggS" || string(b[:4]) == "fLaC" {
		return false
	}
	if len(b) >= 8 && string(b[4:8]) == "ftyp" {
		return false
	}
	if string(b[:3]) == "ID3" {
		return true
	}
	probeLen := min(len(b), 4096)
	_, _, ok := findMPEGFrameSync(b[:probeLen], 0)
	return ok
}

func openRemoteMP3Decoder(ctx context.Context, dataDir string, hr *httpRangeReader) (*remoteMP3Decoder, error) {
	hr.setContext(ctx)
	meta, err := probeRemoteMP3(ctx, hr)
	if err != nil {
		return nil, err
	}
	return &remoteMP3Decoder{
		dataDir:        dataDir,
		hr:             hr,
		meta:           meta,
		indexedByteEnd: meta.firstFrameOffset,
		ring:           newOverlapRing(targetSampleRate * mp3OverlapRingSecs),
		pcmScratch:     make([]byte, 32*1024),
	}, nil
}

func probeRemoteMP3(ctx context.Context, hr *httpRangeReader) (mp3ProbeMeta, error) {
	hr.setContext(ctx)
	head := hr.initialBytes()
	if len(head) < 4 {
		return mp3ProbeMeta{}, errors.New("short MP3 header")
	}

	audioStart := int64(0)
	// Skip one or more leading ID3v2 tags.
	for range 4 {
		var hdrBuf [10]byte
		if audioStart+10 <= int64(len(head)) {
			copy(hdrBuf[:], head[audioStart:audioStart+10])
		} else {
			if _, err := hr.Seek(audioStart, io.SeekStart); err != nil {
				return mp3ProbeMeta{}, err
			}
			n, rerr := readAtMostWithContext(ctx, hr, hdrBuf[:])
			if rerr != nil && !errors.Is(rerr, io.EOF) {
				return mp3ProbeMeta{}, rerr
			}
			if n < 10 {
				break
			}
		}
		if string(hdrBuf[:3]) != "ID3" ||
			hdrBuf[6]&0x80 != 0 || hdrBuf[7]&0x80 != 0 || hdrBuf[8]&0x80 != 0 || hdrBuf[9]&0x80 != 0 {
			break
		}
		tagSize := int64(hdrBuf[6])<<21 | int64(hdrBuf[7])<<14 | int64(hdrBuf[8])<<7 | int64(hdrBuf[9])
		next := audioStart + 10 + tagSize
		if hdrBuf[5]&0x10 != 0 {
			next += 10 // ID3v2 footer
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
		if _, err := hr.Seek(audioStart, io.SeekStart); err != nil {
			return mp3ProbeMeta{}, err
		}
		buf := make([]byte, 32*1024)
		n, rerr := readAtMostWithContext(ctx, hr, buf)
		if rerr != nil && !errors.Is(rerr, io.EOF) {
			return mp3ProbeMeta{}, rerr
		}
		scanBuf = buf[:n]
	}

	off, hdr, ok := findMPEGFrameSync(scanBuf, 0)
	if !ok {
		return mp3ProbeMeta{}, errors.New("no valid MPEG Layer III frame found")
	}

	firstFrameOffset := audioStart + int64(off)
	// Skip non-audio Xing/Info/VBRI header frame when present so it is not
	// decoded as a leading frame of silence.
	frameEnd := off + hdr.frameSize
	if frameEnd <= len(scanBuf) && isXingOrVBRIFrame(scanBuf[off:frameEnd], hdr) {
		if frameEnd+4 <= len(scanBuf) {
			if nh, nok := parseMPEGHeader(scanBuf[frameEnd:]); nok && nh.sampleRate == hdr.sampleRate && nh.mpeg1 == hdr.mpeg1 {
				firstFrameOffset += int64(hdr.frameSize)
				hdr = nh
			}
		} else {
			firstFrameOffset += int64(hdr.frameSize)
		}
	}

	return mp3ProbeMeta{
		firstFrameOffset: firstFrameOffset,
		mpeg1:            hdr.mpeg1,
		sampleRate:       hdr.sampleRate,
		channels:         hdr.channels,
		samplesPerFrame:  hdr.samplesPerFrame,
	}, nil
}

func (d *remoteMP3Decoder) abortActiveStream() {
	d.streamMu.Lock()
	st := d.stream
	d.streamMu.Unlock()
	if st != nil {
		st.Abort()
	}
}

func (d *remoteMP3Decoder) setStream(st mediaStream) {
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
	d.scanner = nil
	d.feeder = nil
	d.dec = nil
	d.rs = nil
	d.cursorValid = false
	d.cursorEOF = false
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
		entry := mp3FrameEntry{
			offset:      offset,
			startSample: d.indexedSamples,
			samples:     int32(hdr.samplesPerFrame),
			size:        int32(hdr.frameSize),
		}
		d.frames = append(d.frames, entry)
		d.indexedByteEnd = offset + int64(hdr.frameSize)
		d.indexedSamples += int64(hdr.samplesPerFrame)
		return len(d.frames) - 1, entry
	}
	// Re-reading an already-indexed frame after a seek; binary search by offset.
	lo, hi := 0, len(d.frames)-1
	for lo <= hi {
		mid := (lo + hi) / 2
		if d.frames[mid].offset == offset {
			return mid, d.frames[mid]
		}
		if d.frames[mid].offset < offset {
			lo = mid + 1
		} else {
			hi = mid - 1
		}
	}
	return -1, mp3FrameEntry{
		offset:  offset,
		samples: int32(hdr.samplesPerFrame),
		size:    int32(hdr.frameSize),
	}
}

func (d *remoteMP3Decoder) findFrameForSample(targetSrc int64) int {
	lo, hi := 0, len(d.frames)-1
	ans := 0
	for lo <= hi {
		mid := (lo + hi) / 2
		if d.frames[mid].startSample <= targetSrc {
			ans = mid
			lo = mid + 1
		} else {
			hi = mid - 1
		}
	}
	return ans
}

func (d *remoteMP3Decoder) DecodeWindow(ctx context.Context, startMs, durationMs int64) (*DecodedChunk, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if durationMs <= 0 || durationMs > maxWindowDecodeMs || startMs < 0 {
		return nil, errors.New("invalid audio window")
	}
	wantStart := startMs * targetSampleRate / 1000
	wantCount := int(durationMs * targetSampleRate / 1000)
	if wantCount <= 0 {
		return nil, errors.New("invalid audio window")
	}

	d.hr.setContext(ctx)
	d.hr.clearLastErr()
	if d.stream != nil {
		d.stream.SetContext(ctx)
	}

	// Cancel any blocked HTTP stream read immediately if the caller's ctx cancels.
	stopCancel := context.AfterFunc(ctx, d.abortActiveStream)
	defer stopCancel()

	// If we already reached genuine EOF before or at wantStart, return empty EOF immediately.
	if d.cursorValid && d.cursorEOF && wantStart >= d.cursorSamp {
		return writePCMChunk(d.dataDir, startMs, nil, true)
	}
	targetSrc := int64(math.Round(float64(wantStart) * float64(d.meta.sampleRate) / float64(targetSampleRate)))
	if d.indexComplete && targetSrc >= d.indexedSamples {
		return writePCMChunk(d.dataDir, startMs, nil, true)
	}

	// Reuse active streaming cursor when wantStart is inside our overlap ring
	// or just ahead of cursorSamp (up to 5s forward skip without re-syncing).
	const maxForwardSkip = 5 * targetSampleRate
	needSeek := !d.cursorValid ||
		(wantStart < d.ring.startSamp) ||
		(wantStart > d.cursorSamp+maxForwardSkip)

	if needSeek {
		if err := d.seekStream(ctx, wantStart, targetSrc); err != nil {
			return nil, err
		}
	}

	var out []float32
	if d.ring.contains(wantStart) {
		cached := d.ring.sliceFrom(wantStart)
		if len(cached) >= wantCount {
			return writePCMChunk(d.dataDir, startMs, cached[:wantCount], false)
		}
		out = append(out, cached...)
	} else if wantStart > d.cursorSamp && !d.cursorEOF {
		// Advance sequentially by discarding samples up to wantStart.
		skip := wantStart - d.cursorSamp
		if err := d.advanceSamples(ctx, skip, nil); err != nil {
			return nil, err
		}
		// Recover any samples >= wantStart decoded during the final buffer read
		// (which can overshoot wantStart by up to one scratch buffer).
		if d.ring.contains(wantStart) {
			cached := d.ring.sliceFrom(wantStart)
			if len(cached) >= wantCount {
				return writePCMChunk(d.dataDir, startMs, cached[:wantCount], false)
			}
			out = append(out, cached...)
		}
	}

	needMore := wantCount - len(out)
	if needMore > 0 && !d.cursorEOF {
		if err := d.advanceSamples(ctx, int64(needMore), &out); err != nil {
			return nil, err
		}
	}
	if len(out) > wantCount {
		out = out[:wantCount]
	}
	reachedEOF := d.cursorEOF && len(out) < wantCount
	return writePCMChunk(d.dataDir, startMs, out, reachedEOF)
}

func (d *remoteMP3Decoder) seekStream(ctx context.Context, wantStart, targetSrc int64) error {
	// Fast initial start at 0:00 before any frames are indexed.
	if wantStart == 0 && len(d.frames) == 0 && !d.indexComplete {
		return d.openDecoderAt(ctx, d.meta.firstFrameOffset, nil, 0, 0)
	}

	// Case A: targetSrc is already covered by our exact frame index.
	if targetSrc < d.indexedSamples && len(d.frames) > 0 {
		idx := d.findFrameForSample(targetSrc)
		seekIdx := max(0, idx-mp3SeekPreroll)
		skipSrc := targetSrc - d.frames[seekIdx].startSample
		return d.openDecoderAt(ctx, d.frames[seekIdx].offset, nil, skipSrc, wantStart)
	}

	// Case B: targetSrc is at or past known EOF.
	if d.indexComplete {
		d.closeStream()
		d.ring.reset(wantStart)
		d.cursorSamp = wantStart
		d.cursorValid = true
		d.cursorEOF = true
		return nil
	}

	// Case C: scan MPEG frame headers on demand from indexedByteEnd forward until
	// we reach targetSrc (or genuine EOF), reusing the active stream if aligned.
	var sc *mp3FrameScanner
	var st mediaStream
	if d.scanner != nil && d.scanner.err == nil && !d.scanner.eof && d.scanner.streamPos == d.indexedByteEnd {
		sc = d.scanner
		st = d.stream
		// Detach old decoder state while keeping the open HTTP stream alive.
		d.dec = nil
		d.rs = nil
		d.feeder = nil
		d.cursorValid = false
		d.cursorEOF = false
		st.SetContext(ctx)
	} else {
		d.closeStream()
		var err error
		st, err = d.hr.openRangeStream(ctx, d.indexedByteEnd)
		if err != nil {
			return err
		}
		d.setStream(st)
		sc = newMP3FrameScanner(d, st, d.indexedByteEnd)
		d.scanner = sc
	}

	type scannedFrame struct {
		idx int
		raw []byte
	}
	var tail []scannedFrame
	var targetIdx int = -1

	for {
		if err := ctx.Err(); err != nil {
			d.closeStream()
			return err
		}
		idx, entry, rawView, err := sc.nextFrame()
		if err != nil {
			if errors.Is(err, io.EOF) {
				if serr := sc.transportErr(); serr != nil {
					d.closeStream()
					return serr
				}
				d.indexComplete = true
				d.closeStream()
				d.ring.reset(wantStart)
				d.cursorSamp = wantStart
				d.cursorValid = true
				d.cursorEOF = true
				return nil
			}
			d.closeStream()
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return err
		}
		// Only retain copies of the final mp3SeekPreroll+1 frames near targetSrc;
		// earlier frames during long scans allocate zero bytes.
		if entry.startSample+int64(entry.samples)*(mp3SeekPreroll+2) > targetSrc {
			cp := make([]byte, len(rawView))
			copy(cp, rawView)
			tail = append(tail, scannedFrame{idx: idx, raw: cp})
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

	// If our sliding tail holds every frame from seekIdx..targetIdx, start go-mp3
	// directly on the already-open stream with zero extra HTTP requests.
	if len(tail) > 0 && tail[0].idx <= seekIdx {
		var preloaded []byte
		for _, sf := range tail {
			if sf.idx >= seekIdx {
				preloaded = append(preloaded, sf.raw...)
			}
		}
		return d.initDecoderOnScanner(ctx, st, sc, preloaded, skipSrc, wantStart)
	}

	// Rare boundary case (target was <2 frames past previous indexedByteEnd):
	// seekIdx is already in d.frames, so open cleanly at seekIdx's exact offset.
	return d.openDecoderAt(ctx, d.frames[seekIdx].offset, nil, skipSrc, wantStart)
}

func (d *remoteMP3Decoder) openDecoderAt(ctx context.Context, byteOffset int64, preloaded []byte, skipSrc, wantStart int64) error {
	d.closeStream()
	st, err := d.hr.openRangeStream(ctx, byteOffset)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return err
	}
	d.setStream(st)
	sc := newMP3FrameScanner(d, st, byteOffset)
	d.scanner = sc
	return d.initDecoderOnScanner(ctx, st, sc, preloaded, skipSrc, wantStart)
}

func (d *remoteMP3Decoder) initDecoderOnScanner(ctx context.Context, st mediaStream, sc *mp3FrameScanner, preloaded []byte, skipSrc, wantStart int64) error {
	feeder := &mp3FrameFeeder{
		scanner: sc,
		pending: preloaded,
	}
	dec, err := safeNewGoMP3Decoder(feeder)
	if err != nil {
		tErr := d.activeTransportErr(feeder, st)
		d.closeStream()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if tErr != nil {
			return tErr
		}
		if errors.Is(err, io.EOF) {
			d.indexComplete = true
			d.ring.reset(wantStart)
			d.cursorSamp = wantStart
			d.cursorValid = true
			d.cursorEOF = true
			return nil
		}
		return err
	}

	rs, err := newMonoResampler(dec.SampleRate(), 2) // go-mp3 always outputs stereo S16LE
	if err != nil {
		d.closeStream()
		return err
	}

	d.setStream(st)
	d.scanner = sc
	d.feeder = feeder
	d.dec = dec
	d.rs = rs
	d.cursorValid = true
	d.cursorEOF = false
	d.cursorSamp = wantStart
	d.ring.reset(wantStart)

	// Discard exact preroll source samples (4 bytes per stereo S16LE frame) before resampling.
	if skipSrc > 0 {
		remBytes := skipSrc * 4
		for remBytes > 0 {
			if err := ctx.Err(); err != nil {
				d.closeStream()
				return err
			}
			chunk := len(d.pcmScratch)
			if remBytes < int64(chunk) {
				chunk = int(remBytes)
			}
			n, rerr := safeReadGoMP3(d.dec, d.pcmScratch[:chunk])
			if tErr := d.activeTransportErr(d.feeder, d.stream); tErr != nil {
				d.closeStream()
				if ctx.Err() != nil {
					return ctx.Err()
				}
				return tErr
			}
			remBytes -= int64(n)
			if rerr == io.EOF {
				d.cursorEOF = true
				break
			}
			if rerr != nil {
				d.closeStream()
				if ctx.Err() != nil {
					return ctx.Err()
				}
				return rerr
			}
		}
	}
	return nil
}

func (d *remoteMP3Decoder) activeTransportErr(feeder *mp3FrameFeeder, st mediaStream) error {
	if feeder != nil && feeder.sticky != nil {
		return feeder.sticky
	}
	if feeder != nil && feeder.scanner != nil {
		if err := feeder.scanner.transportErr(); err != nil {
			return err
		}
	}
	if st != nil {
		if err := st.Err(); err != nil {
			return err
		}
	}
	return nil
}

func (d *remoteMP3Decoder) advanceSamples(ctx context.Context, count int64, dst *[]float32) error {
	var collected int64
	var outBuf []float32
	for collected < count && !d.cursorEOF {
		if err := ctx.Err(); err != nil {
			d.closeStream()
			return err
		}
		n, rerr := safeReadGoMP3(d.dec, d.pcmScratch)
		if tErr := d.activeTransportErr(d.feeder, d.stream); tErr != nil {
			d.closeStream()
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return tErr
		}
		if n > 0 {
			aligned := n - (n % 4) // S16LE stereo = 4 bytes/frame
			outBuf = d.rs.pushStereoS16LE(outBuf[:0], d.pcmScratch[:aligned])
		} else {
			outBuf = outBuf[:0]
		}
		if rerr == io.EOF {
			outBuf = d.rs.flush(outBuf)
			d.cursorEOF = true
		} else if rerr != nil {
			d.closeStream()
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return rerr
		}

		if len(outBuf) > 0 {
			d.ring.append(outBuf)
			d.cursorSamp += int64(len(outBuf))
			take := outBuf
			if collected+int64(len(take)) > count {
				take = take[:count-collected]
			}
			if dst != nil {
				*dst = append(*dst, take...)
			}
			collected += int64(len(take))
		}
	}
	return nil
}

// ---- Exact MPEG Layer III frame scanner & go-mp3 feeder ----

type mp3FrameScanner struct {
	owner      *remoteMP3Decoder
	stream     mediaStream
	streamPos  int64 // file byte offset of buf[bufPos]
	buf        []byte
	bufPos     int
	atBoundary bool
	eof        bool
	err        error
	readTmp    []byte
}

func newMP3FrameScanner(owner *remoteMP3Decoder, stream mediaStream, startOffset int64) *mp3FrameScanner {
	return &mp3FrameScanner{
		owner:      owner,
		stream:     stream,
		streamPos:  startOffset,
		atBoundary: true,
		readTmp:    make([]byte, 16*1024),
	}
}

func (s *mp3FrameScanner) transportErr() error {
	if s.err != nil {
		return s.err
	}
	if s.stream != nil {
		return s.stream.Err()
	}
	return nil
}

func (s *mp3FrameScanner) avail() int {
	return len(s.buf) - s.bufPos
}

func (s *mp3FrameScanner) fill(need int) error {
	if s.err != nil {
		return s.err
	}
	if s.avail() >= need || s.eof {
		return nil
	}
	if s.bufPos > 0 {
		rem := copy(s.buf, s.buf[s.bufPos:])
		s.buf = s.buf[:rem]
		s.bufPos = 0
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
			return nil
		}
		if err != nil {
			s.err = err
			return err
		}
	}
	return nil
}

func (s *mp3FrameScanner) nextFrame() (int, mp3FrameEntry, []byte, error) {
	for {
		if err := s.fill(4); err != nil {
			return -1, mp3FrameEntry{}, nil, err
		}
		if s.avail() < 4 {
			return -1, mp3FrameEntry{}, nil, io.EOF
		}

		hdr, ok := parseMPEGHeader(s.buf[s.bufPos:])
		if !ok || hdr.sampleRate != s.owner.meta.sampleRate || hdr.mpeg1 != s.owner.meta.mpeg1 {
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
			// Incomplete trailing frame at genuine EOF.
			return -1, mp3FrameEntry{}, nil, io.EOF
		}
		if !s.atBoundary && s.avail() >= hdr.frameSize+4 {
			nh, nok := parseMPEGHeader(s.buf[s.bufPos+hdr.frameSize:])
			if !nok || nh.sampleRate != hdr.sampleRate || nh.mpeg1 != hdr.mpeg1 {
				s.bufPos++
				s.streamPos++
				continue
			}
		} else if !s.atBoundary && s.avail() >= 3 && s.buf[s.bufPos] == 'T' && s.buf[s.bufPos+1] == 'A' && s.buf[s.bufPos+2] == 'G' {
			return -1, mp3FrameEntry{}, nil, io.EOF
		}

		frameOff := s.streamPos
		// Return a zero-copy view into s.buf; valid until the next fill().
		raw := s.buf[s.bufPos : s.bufPos+hdr.frameSize]
		s.bufPos += hdr.frameSize
		s.streamPos += int64(hdr.frameSize)
		s.atBoundary = true

		idx, entry := s.owner.recordFrame(frameOff, hdr)
		return idx, entry, raw, nil
	}
}

type mp3FrameFeeder struct {
	scanner  *mp3FrameScanner
	pending  []byte
	frameBuf []byte
	sticky   error
}

func (f *mp3FrameFeeder) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if f.sticky != nil {
		return 0, f.sticky
	}
	if len(f.pending) == 0 {
		_, _, raw, err := f.scanner.nextFrame()
		if err != nil {
			if errors.Is(err, io.EOF) {
				if serr := f.scanner.transportErr(); serr != nil {
					f.sticky = serr
					return 0, serr
				}
				f.scanner.owner.indexComplete = true
				return 0, io.EOF
			}
			f.sticky = err
			return 0, err
		}
		if len(raw) <= len(p) {
			return copy(p, raw), nil
		}
		f.frameBuf = append(f.frameBuf[:0], raw...)
		f.pending = f.frameBuf
	}
	n := copy(p, f.pending)
	f.pending = f.pending[n:]
	return n, nil
}

func safeNewGoMP3Decoder(r io.Reader) (dec *gomp3.Decoder, err error) {
	defer func() {
		if rec := recover(); rec != nil {
			dec = nil
			err = fmt.Errorf("mp3 decoder init panic: %v", rec)
		}
	}()
	return gomp3.NewDecoder(r)
}

func safeReadGoMP3(dec *gomp3.Decoder, buf []byte) (n int, err error) {
	defer func() {
		if rec := recover(); rec != nil {
			n = 0
			err = fmt.Errorf("mp3 decoder read panic: %v", rec)
		}
	}()
	return dec.Read(buf)
}

// ---- Minimal MPEG Audio Layer III frame & Xing/VBRI parser ----

type mpegFrameHeader struct {
	mpeg1           bool
	hasCRC          bool
	layer           int
	bitrateKbps     int
	sampleRate      int
	channels        int
	samplesPerFrame int
	frameSize       int
	sideInfoSize    int
}

var (
	mpeg1L3Bitrates = [16]int{0, 32, 40, 48, 56, 64, 80, 96, 112, 128, 160, 192, 224, 256, 320, 0}
	mpeg2L3Bitrates = [16]int{0, 8, 16, 24, 32, 40, 48, 56, 64, 80, 96, 112, 128, 144, 160, 0}
	mpeg1Rates      = [4]int{44100, 48000, 32000, 0}
	mpeg2Rates      = [4]int{22050, 24000, 16000, 0}
	mpeg25Rates     = [4]int{11025, 12000, 8000, 0}
)

func parseMPEGHeader(b []byte) (mpegFrameHeader, bool) {
	if len(b) < 4 || b[0] != 0xff || (b[1]&0xe0) != 0xe0 {
		return mpegFrameHeader{}, false
	}
	verBits := (b[1] >> 3) & 0x03
	layerBits := (b[1] >> 1) & 0x03
	if verBits == 1 || layerBits != 1 { // Require Layer III (01) and non-reserved version
		return mpegFrameHeader{}, false
	}
	hasCRC := (b[1] & 0x01) == 0
	brIdx := (b[2] >> 4) & 0x0f
	srIdx := (b[2] >> 2) & 0x03
	pad := int((b[2] >> 1) & 0x01)
	chanMode := (b[3] >> 6) & 0x03

	if brIdx == 0 || brIdx == 15 || srIdx == 3 {
		return mpegFrameHeader{}, false
	}
	mpeg1 := verBits == 3
	var br, sr, spf, side int
	channels := 2
	if chanMode == 3 {
		channels = 1
	}
	if mpeg1 {
		br = mpeg1L3Bitrates[brIdx]
		sr = mpeg1Rates[srIdx]
		spf = 1152
		if channels == 1 {
			side = 17
		} else {
			side = 32
		}
	} else {
		br = mpeg2L3Bitrates[brIdx]
		if verBits == 2 {
			sr = mpeg2Rates[srIdx]
		} else {
			sr = mpeg25Rates[srIdx]
		}
		spf = 576
		if channels == 1 {
			side = 9
		} else {
			side = 17
		}
	}
	if br == 0 || sr == 0 {
		return mpegFrameHeader{}, false
	}
	frameSize := (spf/8)*br*1000/sr + pad
	if frameSize < 24 {
		return mpegFrameHeader{}, false
	}
	return mpegFrameHeader{
		mpeg1:           mpeg1,
		hasCRC:          hasCRC,
		layer:           3,
		bitrateKbps:     br,
		sampleRate:      sr,
		channels:        channels,
		samplesPerFrame: spf,
		frameSize:       frameSize,
		sideInfoSize:    side,
	}, true
}

func findMPEGFrameSync(b []byte, from int) (int, mpegFrameHeader, bool) {
	for i := from; i+4 <= len(b); i++ {
		h1, ok := parseMPEGHeader(b[i:])
		if !ok {
			continue
		}
		next := i + h1.frameSize
		if next+4 > len(b) {
			// Accept a single unverified frame only if the buffer starts right at it
			// and is too small to hold a second frame (e.g. tiny 1-frame clip).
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

func isXingOrVBRIFrame(frame []byte, hdr mpegFrameHeader) bool {
	xingOff := 4 + hdr.sideInfoSize
	if hdr.hasCRC {
		xingOff += 2
	}
	if xingOff+4 <= len(frame) {
		tag := string(frame[xingOff : xingOff+4])
		if tag == "Xing" || tag == "Info" {
			return true
		}
	}
	if len(frame) >= 40 && string(frame[36:40]) == "VBRI" {
		return true
	}
	return false
}
