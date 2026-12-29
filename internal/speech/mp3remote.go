package speech

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"sync"

	gomp3 "github.com/hajimehoshi/go-mp3"
)

const (
	mp3OverlapRingSecs   = 6         // retain 6s of 16 kHz output (covers 2s progressive overlap + overshoot)
	mp3SeekPreroll       = 2         // MPEG frames decoded ahead of target for bit-reservoir warmup
	mp3FastSeekMinBytes  = 32 * 1024 // jump directly via HTTP Range when target is >32 KiB ahead
	mp3CBRProbeFrames    = 12        // consecutive equal-bitrate frames confirming CBR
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

	// Fast Range seek metadata (parsed from Xing/Info/VBRI or constant probe bitrates).
	hasXingTOC     bool
	xingTOC        [100]byte
	totalFrames    int64 // >0 when Xing/Info/VBRI specifies total audio frames
	totalBytes     int64 // >0 when Xing/Info/VBRI specifies total audio bytes
	vbriOffsets    []int64
	vbriFramesStep int64
	isCBR          bool
	cbrBitrateKbps int
}

// estimateByteOffset maps targetSrc (source samples) to an approximate byte
// offset for O(1) HTTP Range seeking using VBRI table, Xing TOC, or CBR bitrate.
// Returns ok=false for VBR-without-TOC streams so callers fall back to linear scan.
func (m *mp3ProbeMeta) estimateByteOffset(targetSrc, fileTotalSize int64) (byteOff int64, avgFrameBytes float64, ok bool) {
	if targetSrc <= 0 || m.sampleRate <= 0 || m.samplesPerFrame <= 0 {
		return m.firstFrameOffset, 0, false
	}
	targetFrame := float64(targetSrc) / float64(m.samplesPerFrame)

	// 1. CBR (from "Info" tag or constant frame bitrates during probe): sub-frame accurate.
	if m.isCBR && m.cbrBitrateKbps > 0 {
		avg := float64(m.samplesPerFrame) / 8.0 * float64(m.cbrBitrateKbps) * 1000.0 / float64(m.sampleRate)
		off := m.firstFrameOffset + int64(math.Round(targetFrame*avg))
		return off, avg, true
	}

	// 2. VBRI seek table: exact cumulative byte offsets per vbriFramesStep frames.
	if len(m.vbriOffsets) >= 2 && m.vbriFramesStep > 0 {
		fIdx := targetFrame / float64(m.vbriFramesStep)
		idx := int(fIdx)
		frac := fIdx - float64(idx)
		if idx >= len(m.vbriOffsets)-1 {
			last := m.vbriOffsets[len(m.vbriOffsets)-1]
			avg := float64(last-m.firstFrameOffset) / max(1.0, float64((len(m.vbriOffsets)-1)*int(m.vbriFramesStep)))
			return last, avg, true
		}
		o0, o1 := m.vbriOffsets[idx], m.vbriOffsets[idx+1]
		off := o0 + int64(math.Round(frac*float64(o1-o0)))
		avg := float64(o1-o0) / float64(m.vbriFramesStep)
		return off, max(avg, 64), true
	}

	// 3. Xing 100-entry TOC (1% resolution with linear interpolation).
	if m.hasXingTOC && m.totalFrames > 0 {
		audioBytes := m.totalBytes
		if audioBytes <= 0 && fileTotalSize > m.firstFrameOffset {
			audioBytes = fileTotalSize - m.firstFrameOffset
		}
		if audioBytes <= 0 {
			return 0, 0, false
		}
		pct := (targetFrame / float64(m.totalFrames)) * 100.0
		var fa, fb float64
		if pct <= 0 {
			fa, fb = float64(m.xingTOC[0]), float64(m.xingTOC[0])
		} else if pct >= 100.0 {
			fa, fb = 256.0, 256.0
		} else {
			idx := int(pct)
			fa = float64(m.xingTOC[idx])
			if idx < 99 {
				fb = float64(m.xingTOC[idx+1])
			} else {
				fb = 256.0
			}
			frac := pct - float64(idx)
			fa = fa + frac*(fb-fa)
		}
		off := m.firstFrameOffset + int64(math.Round((fa/256.0)*float64(audioBytes)))
		avg := float64(audioBytes) / float64(m.totalFrames)
		return off, max(avg, 64), true
	}

	return 0, 0, false
}

// remoteMP3Decoder decodes progressive audio windows from a remote HTTP MP3
// without triggering go-mp3's full-file frame scan. Contiguous windows stay on
// one open HTTP stream with a 6s overlap ring; distant seeks on CBR/Xing/VBRI
// streams jump directly via HTTP Range while VBR-without-TOC falls back cleanly
// to on-demand frame header scanning.
type remoteMP3Decoder struct {
	hr   *httpRangeReader
	meta mp3ProbeMeta

	// On-demand sample-exact contiguous MPEG Layer III frame index.
	frames         []mp3FrameEntry
	indexedByteEnd int64
	indexedSamples int64
	indexComplete  bool

	// Active sequential decoding cursor.
	streamMu   sync.Mutex
	stream     mediaStream
	frameStrm  *mp3FrameStream
	dec        *gomp3.Decoder
	rs         *monoResampler
	sess       windowSession
	pcmScratch []byte
}

func looksLikeMP3Probe(b []byte) bool {
	if len(b) < 4 {
		return false
	}
	if string(b[:4]) == "RIFF" || string(b[:4]) == "OggS" || string(b[:4]) == "fLaC" {
		return false
	}
	if len(b) >= 8 && string(b[4:8]) == "ftyp" {
		return false
	}
	if string(b[:3]) == "ID3" {
		return true
	}
	_, _, ok := findMPEGFrameSync(b[:min(len(b), 4096)], 0)
	return ok
}

func openRemoteMP3Decoder(ctx context.Context, hr *httpRangeReader) (*remoteMP3Decoder, error) {
	hr.setContext(ctx)
	meta, err := probeRemoteMP3(ctx, hr)
	if err != nil {
		return nil, err
	}
	return &remoteMP3Decoder{
		hr:             hr,
		meta:           meta,
		indexedByteEnd: meta.firstFrameOffset,
		sess:           newWindowSession(mp3OverlapRingSecs, 5),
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

	meta := mp3ProbeMeta{
		firstFrameOffset: audioStart + int64(off),
		mpeg1:            hdr.mpeg1,
		sampleRate:       hdr.sampleRate,
		channels:         hdr.channels,
		samplesPerFrame:  hdr.samplesPerFrame,
	}

	// Parse Xing/Info/VBRI seek header if present and advance past it so it is
	// not decoded as a leading frame of silence.
	scanPos := off
	frameEnd := off + hdr.frameSize
	if frameEnd <= len(scanBuf) && parseXingOrVBRI(scanBuf[off:frameEnd], hdr, &meta) {
		meta.firstFrameOffset += int64(hdr.frameSize)
		scanPos = frameEnd
		if frameEnd+4 <= len(scanBuf) {
			if nh, nok := parseMPEGHeader(scanBuf[frameEnd:]); nok && nh.sampleRate == hdr.sampleRate && nh.mpeg1 == hdr.mpeg1 {
				hdr = nh
				meta.channels = nh.channels
				meta.samplesPerFrame = nh.samplesPerFrame
			}
		}
	}

	// Detect CBR over initial probe frames (also covers "Info" CBR files).
	if !meta.hasXingTOC && len(meta.vbriOffsets) == 0 {
		detectCBRFromProbe(scanBuf[scanPos:], hdr, &meta)
	}
	if meta.isCBR && meta.cbrBitrateKbps == 0 {
		meta.cbrBitrateKbps = hdr.bitrateKbps
	}
	return meta, nil
}

func detectCBRFromProbe(b []byte, first mpegFrameHeader, meta *mp3ProbeMeta) {
	pos, count := 0, 0
	br := first.bitrateKbps
	for pos+4 <= len(b) && count < mp3CBRProbeFrames {
		h, ok := parseMPEGHeader(b[pos:])
		if !ok || h.sampleRate != first.sampleRate || h.mpeg1 != first.mpeg1 {
			break
		}
		if h.bitrateKbps != br {
			meta.isCBR = false
			return
		}
		count++
		pos += h.frameSize
	}
	if count >= mp3CBRProbeFrames || (meta.isCBR && count >= 1) {
		meta.isCBR = true
		meta.cbrBitrateKbps = br
	}
}

func parseXingOrVBRI(frame []byte, hdr mpegFrameHeader, meta *mp3ProbeMeta) bool {
	xingOff := 4 + hdr.sideInfoSize
	if hdr.hasCRC {
		xingOff += 2
	}
	if xingOff+8 <= len(frame) {
		tag := string(frame[xingOff : xingOff+4])
		if tag == "Xing" || tag == "Info" {
			if tag == "Info" {
				meta.isCBR = true
			}
			flags := binary.BigEndian.Uint32(frame[xingOff+4 : xingOff+8])
			p := xingOff + 8
			if flags&0x01 != 0 && p+4 <= len(frame) {
				meta.totalFrames = int64(binary.BigEndian.Uint32(frame[p : p+4]))
				p += 4
			}
			if flags&0x02 != 0 && p+4 <= len(frame) {
				meta.totalBytes = int64(binary.BigEndian.Uint32(frame[p : p+4]))
				p += 4
			}
			if flags&0x04 != 0 && p+100 <= len(frame) {
				copy(meta.xingTOC[:], frame[p:p+100])
				meta.hasXingTOC = true
			}
			return true
		}
	}
	if len(frame) >= 62 && string(frame[36:40]) == "VBRI" {
		meta.totalBytes = int64(binary.BigEndian.Uint32(frame[46:50]))
		meta.totalFrames = int64(binary.BigEndian.Uint32(frame[50:54]))
		numEntries := int(binary.BigEndian.Uint16(frame[54:56]))
		scale := int64(binary.BigEndian.Uint16(frame[56:58]))
		entryBytes := int(binary.BigEndian.Uint16(frame[58:60]))
		framesPerEntry := int64(binary.BigEndian.Uint16(frame[60:62]))
		if numEntries > 0 && framesPerEntry > 0 && entryBytes >= 1 && entryBytes <= 4 && 62+numEntries*entryBytes <= len(frame) {
			offsets := make([]int64, numEntries+1)
			cum := meta.firstFrameOffset + int64(hdr.frameSize)
			offsets[0] = cum
			p := 62
			for i := range numEntries {
				var v int64
				for range entryBytes {
					v = (v << 8) | int64(frame[p])
					p++
				}
				cum += v * scale
				offsets[i+1] = cum
			}
			meta.vbriOffsets = offsets
			meta.vbriFramesStep = framesPerEntry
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
	d.frameStrm = nil
	d.dec = nil
	d.rs = nil
	d.sess.cursorValid = false
	d.sess.cursorEOF = false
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
	return -1, mp3FrameEntry{offset: offset, samples: int32(hdr.samplesPerFrame), size: int32(hdr.frameSize)}
}

func (d *remoteMP3Decoder) findFrameForSample(targetSrc int64) int {
	lo, hi, ans := 0, len(d.frames)-1, 0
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

	d.hr.setContext(ctx)
	d.hr.clearLastErr()
	if d.stream != nil {
		d.stream.SetContext(ctx)
	}
	stopCancel := context.AfterFunc(ctx, d.abortActiveStream)
	defer stopCancel()

	wantStart := startMs * targetSampleRate / 1000
	targetSrc := int64(math.Round(float64(wantStart) * float64(d.meta.sampleRate) / float64(targetSampleRate)))
	if d.indexComplete && targetSrc >= d.indexedSamples {
		return newMemoryPCMChunk(startMs, nil, true)
	}

	return d.sess.decode(ctx, startMs, durationMs,
		func(wantStart int64) error {
			return d.seekStream(ctx, wantStart, targetSrc)
		},
		func(outBuf []float32) ([]float32, bool, error) {
			n, rerr := safeReadGoMP3(d.dec, d.pcmScratch)
			if tErr := d.activeTransportErr(d.frameStrm, d.stream); tErr != nil {
				d.closeStream()
				if ctx.Err() != nil {
					return outBuf, false, ctx.Err()
				}
				return outBuf, false, tErr
			}
			if n > 0 {
				aligned := n - (n % 4)
				outBuf = d.rs.pushStereoS16LE(outBuf, d.pcmScratch[:aligned])
			}
			if rerr == io.EOF {
				return d.rs.flush(outBuf), true, nil
			}
			if rerr != nil {
				d.closeStream()
				if ctx.Err() != nil {
					return outBuf, false, ctx.Err()
				}
				return outBuf, false, rerr
			}
			return outBuf, false, nil
		},
	)
}

func (d *remoteMP3Decoder) seekStream(ctx context.Context, wantStart, targetSrc int64) error {
	if wantStart == 0 && len(d.frames) == 0 && !d.indexComplete {
		return d.openDecoderAt(ctx, d.meta.firstFrameOffset, nil, 0, 0, true, true)
	}

	// Case A: targetSrc is already covered by our exact frame index.
	if targetSrc < d.indexedSamples && len(d.frames) > 0 {
		idx := d.findFrameForSample(targetSrc)
		seekIdx := max(0, idx-mp3SeekPreroll)
		skipSrc := targetSrc - d.frames[seekIdx].startSample
		return d.openDecoderAt(ctx, d.frames[seekIdx].offset, nil, skipSrc, wantStart, true, true)
	}

	// Case B: targetSrc is at or past known EOF.
	if d.indexComplete {
		d.closeStream()
		d.sess.setCursor(wantStart, true)
		return nil
	}

	// Case C-Fast: direct O(1) HTTP Range jump using CBR / VBRI / Xing TOC.
	if d.hr.supportsRange {
		if estOff, avgFrameBytes, ok := d.meta.estimateByteOffset(targetSrc, d.hr.totalSize); ok && estOff > d.indexedByteEnd+mp3FastSeekMinBytes {
			prerollBytes := int64(math.Ceil(float64(mp3SeekPreroll) * avgFrameBytes))
			seekOff := max(d.meta.firstFrameOffset, estOff-prerollBytes)
			if d.hr.totalSize > 0 && seekOff >= d.hr.totalSize {
				d.closeStream()
				d.sess.setCursor(wantStart, true)
				return nil
			}
			skipSrc := int64(mp3SeekPreroll * d.meta.samplesPerFrame)
			if estOff-d.meta.firstFrameOffset < prerollBytes {
				skipSrc = int64(math.Round(float64(estOff-seekOff) / max(avgFrameBytes, 1.0) * float64(d.meta.samplesPerFrame)))
			}
			return d.openDecoderAt(ctx, seekOff, nil, skipSrc, wantStart, false, false)
		}
	}

	// Case C-Fallback (VBR without TOC, or short forward seek, or non-Range server):
	// scan MPEG frame headers from indexedByteEnd forward to targetSrc.
	var fs *mp3FrameStream
	var st mediaStream
	if d.frameStrm != nil && d.frameStrm.contiguous && d.frameStrm.err == nil && !d.frameStrm.eof && d.frameStrm.streamPos == d.indexedByteEnd {
		fs, st = d.frameStrm, d.stream
		d.dec, d.rs = nil, nil
		d.sess.cursorValid, d.sess.cursorEOF = false, false
		fs.pending = nil
		st.SetContext(ctx)
	} else {
		d.closeStream()
		var err error
		st, err = d.hr.openRangeStream(ctx, d.indexedByteEnd)
		if err != nil {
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
			d.closeStream()
			return err
		}
		idx, entry, rawView, err := fs.nextFrame()
		if err != nil {
			if errors.Is(err, io.EOF) {
				if serr := fs.transportErr(); serr != nil {
					d.closeStream()
					return serr
				}
				d.indexComplete = true
				d.closeStream()
				d.sess.setCursor(wantStart, true)
				return nil
			}
			d.closeStream()
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return err
		}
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
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return err
	}
	d.setStream(st)
	fs := newMP3FrameStream(d, st, byteOffset, atBoundary, contiguous)
	d.frameStrm = fs
	return d.initDecoderOnStream(ctx, st, fs, preloaded, skipSrc, wantStart)
}

func (d *remoteMP3Decoder) initDecoderOnStream(ctx context.Context, st mediaStream, fs *mp3FrameStream, preloaded []byte, skipSrc, wantStart int64) error {
	fs.pending = preloaded
	dec, err := safeNewGoMP3Decoder(fs)
	if err != nil {
		tErr := d.activeTransportErr(fs, st)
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

	rs, err := newMonoResampler(dec.SampleRate(), 2) // go-mp3 always outputs stereo S16LE
	if err != nil {
		d.closeStream()
		return err
	}

	d.setStream(st)
	d.frameStrm = fs
	d.dec = dec
	d.rs = rs
	d.sess.setCursor(wantStart, false)

	if skipSrc > 0 {
		remBytes := skipSrc * 4
		for remBytes > 0 {
			if err := ctx.Err(); err != nil {
				d.closeStream()
				return err
			}
			chunk := int(min(remBytes, int64(len(d.pcmScratch))))
			n, rerr := safeReadGoMP3(d.dec, d.pcmScratch[:chunk])
			if tErr := d.activeTransportErr(d.frameStrm, d.stream); tErr != nil {
				d.closeStream()
				if ctx.Err() != nil {
					return ctx.Err()
				}
				return tErr
			}
			remBytes -= int64(n)
			if rerr == io.EOF {
				d.sess.cursorEOF = true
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

func (d *remoteMP3Decoder) activeTransportErr(fs *mp3FrameStream, st mediaStream) error {
	if fs != nil {
		if err := fs.transportErr(); err != nil {
			return err
		}
	}
	if st != nil {
		return st.Err()
	}
	return nil
}

// ---- Merged MPEG Layer III frame scanner & batched go-mp3 io.Reader ----

type mp3FrameStream struct {
	owner      *remoteMP3Decoder
	stream     mediaStream
	streamPos  int64
	buf        []byte
	bufPos     int
	atBoundary bool
	contiguous bool
	eof        bool
	err        error
	readTmp    []byte
	pending    []byte
	frameBuf   []byte
}

func newMP3FrameStream(owner *remoteMP3Decoder, stream mediaStream, startOffset int64, atBoundary, contiguous bool) *mp3FrameStream {
	return &mp3FrameStream{
		owner:      owner,
		stream:     stream,
		streamPos:  startOffset,
		atBoundary: atBoundary,
		contiguous: contiguous,
		readTmp:    make([]byte, 16*1024),
	}
}

func (s *mp3FrameStream) transportErr() error {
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

func (s *mp3FrameStream) nextFrame() (int, mp3FrameEntry, []byte, error) {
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
		raw := s.buf[s.bufPos : s.bufPos+hdr.frameSize]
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

// Read fills p with as many already-buffered valid MPEG frames as fit per call,
// cutting go-mp3 Read() calls 10x-40x without triggering extra blocking reads.
func (s *mp3FrameStream) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if s.err != nil {
		return 0, s.err
	}
	written := 0
	if len(s.pending) > 0 {
		n := copy(p, s.pending)
		s.pending = s.pending[n:]
		written += n
		if written == len(p) {
			return written, nil
		}
	}
	for written < len(p) {
		// Once we have delivered at least one frame, only pull additional
		// frames that are already buffered in s.buf (no extra blocking I/O).
		if written > 0 {
			if s.avail() < 4 {
				break
			}
			hdr, ok := parseMPEGHeader(s.buf[s.bufPos:])
			if !ok || hdr.sampleRate != s.owner.meta.sampleRate || hdr.mpeg1 != s.owner.meta.mpeg1 || s.avail() < hdr.frameSize || hdr.frameSize > len(p)-written {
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
			s.frameBuf = append(s.frameBuf[:0], raw[n:]...)
			s.pending = s.frameBuf
			return written + n, nil
		}
	}
	return written, nil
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

// ---- Minimal MPEG Audio Layer III frame parser ----

type mpegFrameHeader struct {
	mpeg1           bool
	hasCRC          bool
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
	if verBits == 1 || ((b[1]>>1)&0x03) != 1 {
		return mpegFrameHeader{}, false
	}
	brIdx, srIdx := (b[2]>>4)&0x0f, (b[2]>>2)&0x03
	if brIdx == 0 || brIdx == 15 || srIdx == 3 {
		return mpegFrameHeader{}, false
	}
	pad := int((b[2] >> 1) & 0x01)
	channels := 2
	if (b[3]>>6)&0x03 == 3 {
		channels = 1
	}
	mpeg1 := verBits == 3
	var br, sr, spf, side int
	if mpeg1 {
		br, sr, spf, side = mpeg1L3Bitrates[brIdx], mpeg1Rates[srIdx], 1152, 32
		if channels == 1 {
			side = 17
		}
	} else {
		br, spf, side = mpeg2L3Bitrates[brIdx], 576, 17
		if verBits == 2 {
			sr = mpeg2Rates[srIdx]
		} else {
			sr = mpeg25Rates[srIdx]
		}
		if channels == 1 {
			side = 9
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
		hasCRC:          (b[1] & 0x01) == 0,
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
