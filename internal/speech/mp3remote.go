package speech

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"sync"

	gomp3 "github.com/hajimehoshi/go-mp3"
)

// remoteMP3Decoder decodes progressive audio windows from a remote HTTP MP3
// without triggering go-mp3's full-file frame scan. Adjacent progressive
// windows continue on the same open HTTP stream using a 2-second overlap ring;
// random seeks jump via Xing/VBRI TOC or CBR byte-offset estimation with a
// 4-frame bit-reservoir preroll.
type remoteMP3Decoder struct {
	dataDir string
	hr      *httpRangeReader
	meta    mp3ProbeMeta

	// Active sequential decoding cursor.
	streamMu     sync.Mutex
	streamCancel context.CancelFunc
	streamBody   io.ReadCloser
	dec          *gomp3.Decoder
	rs           *monoResampler
	ring         *overlapRing
	cursorSamp   int64 // total 16 kHz output samples decoded into ring end
	cursorValid  bool
	cursorEOF    bool
	pcmScratch   []byte
	f32Scratch   []float32
}

type mp3ProbeMeta struct {
	firstFrameOffset int64
	sampleRate       int
	channels         int
	samplesPerFrame  int
	bitrateBps       int64
	isVBR            bool
	hasXingTOC       bool
	xingTOC          [100]byte
	totalFrames      int64
	audioBytes       int64
	durationMs       int64
}

func looksLikeMP3Probe(b []byte) bool {
	if len(b) >= 3 && string(b[:3]) == "ID3" {
		return true
	}
	_, _, ok := findMPEGFrameSync(b, 0)
	return ok
}

func openRemoteMP3Decoder(ctx context.Context, dataDir string, hr *httpRangeReader) (*remoteMP3Decoder, error) {
	hr.setContext(ctx)
	meta, err := probeRemoteMP3(ctx, hr)
	if err != nil {
		return nil, err
	}
	return &remoteMP3Decoder{
		dataDir:    dataDir,
		hr:         hr,
		meta:       meta,
		ring:       newOverlapRing(targetSampleRate * 2),
		pcmScratch: make([]byte, 32*1024),
	}, nil
}

func probeRemoteMP3(ctx context.Context, hr *httpRangeReader) (mp3ProbeMeta, error) {
	hr.setContext(ctx)
	head := hr.initialBytes()
	if len(head) < 4 {
		return mp3ProbeMeta{}, errors.New("short MP3 header")
	}

	audioStart := int64(0)
	if len(head) >= 10 && string(head[:3]) == "ID3" {
		if head[6]&0x80 == 0 && head[7]&0x80 == 0 && head[8]&0x80 == 0 && head[9]&0x80 == 0 {
			tagSize := int64(head[6])<<21 | int64(head[7])<<14 | int64(head[8])<<7 | int64(head[9])
			audioStart = 10 + tagSize
			if head[5]&0x10 != 0 {
				audioStart += 10 // ID3v2 footer
			}
		}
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
		sampleRate:       hdr.sampleRate,
		channels:         hdr.channels,
		samplesPerFrame:  hdr.samplesPerFrame,
		bitrateBps:       int64(hdr.bitrateKbps) * 1000,
	}
	if hr.totalSize > meta.firstFrameOffset {
		meta.audioBytes = hr.totalSize - meta.firstFrameOffset
	}

	// Inspect first frame for Xing/Info or VBRI header.
	frameEnd := min(off+hdr.frameSize, len(scanBuf))
	firstFrame := scanBuf[off:frameEnd]
	parseXingOrVBRI(firstFrame, hdr, &meta)

	// Detect VBR without Xing header by checking subsequent frames in the probe buffer.
	if !meta.isVBR {
		cur := off + hdr.frameSize
		checked := 0
		for cur+4 <= len(scanBuf) && checked < 8 {
			nh, valid := parseMPEGHeader(scanBuf[cur:])
			if !valid || nh.sampleRate != hdr.sampleRate || nh.layer != hdr.layer {
				break
			}
			if nh.bitrateKbps != hdr.bitrateKbps {
				meta.isVBR = true
				break
			}
			cur += nh.frameSize
			checked++
		}
	}
	if meta.durationMs == 0 && meta.totalFrames > 0 && meta.sampleRate > 0 {
		meta.durationMs = meta.totalFrames * int64(meta.samplesPerFrame) * 1000 / int64(meta.sampleRate)
	}
	if meta.durationMs == 0 && meta.audioBytes > 0 && meta.bitrateBps > 0 {
		meta.durationMs = meta.audioBytes * 8 * 1000 / meta.bitrateBps
	}
	return meta, nil
}

func (d *remoteMP3Decoder) abortActiveStream() {
	d.streamMu.Lock()
	cancel := d.streamCancel
	body := d.streamBody
	d.streamMu.Unlock()
	if cancel != nil {
		cancel()
	}
	if body != nil {
		_ = body.Close()
	}
}

func (d *remoteMP3Decoder) closeStream() {
	d.streamMu.Lock()
	cancel := d.streamCancel
	body := d.streamBody
	d.streamCancel = nil
	d.streamBody = nil
	d.streamMu.Unlock()
	if cancel != nil {
		cancel()
	}
	if body != nil {
		_ = body.Close()
	}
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

func (d *remoteMP3Decoder) DecodeWindow(ctx context.Context, startMs, durationMs int64) (*DecodedChunk, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	wantStart := startMs * targetSampleRate / 1000
	wantCount := int(durationMs * targetSampleRate / 1000)
	if wantCount <= 0 {
		return nil, errors.New("invalid audio window")
	}

	// Cancel any blocked HTTP stream read immediately if the caller's ctx cancels.
	stopCancel := context.AfterFunc(ctx, d.abortActiveStream)
	defer stopCancel()

	// Reuse active streaming cursor when wantStart is inside our 2s overlap ring
	// or just ahead of cursorSamp (up to 5s forward skip without reopening HTTP).
	const maxForwardSkip = 5 * targetSampleRate
	needSeek := !d.cursorValid ||
		(wantStart < d.ring.startSamp) ||
		(wantStart > d.cursorSamp+maxForwardSkip)

	if needSeek {
		if err := d.seekStream(ctx, startMs, wantStart); err != nil {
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
	} else if wantStart > d.cursorSamp {
		// Advance sequentially by discarding samples up to wantStart.
		skip := wantStart - d.cursorSamp
		if err := d.advanceSamples(ctx, skip, nil); err != nil {
			return nil, err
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

func (d *remoteMP3Decoder) seekStream(ctx context.Context, startMs, wantStart int64) error {
	d.closeStream()

	var (
		byteOffset     int64
		prerollFrames  int
		skipDecodedOut int64
	)
	if !d.hr.supportsRange || startMs == 0 {
		byteOffset = d.meta.firstFrameOffset
		skipDecodedOut = wantStart
	} else {
		est := d.estimateByteOffset(startMs)
		const prerollBytes = 4096
		if est > d.meta.firstFrameOffset+prerollBytes {
			byteOffset = est - prerollBytes
			prerollFrames = 4
		} else {
			byteOffset = d.meta.firstFrameOffset
		}
	}

	streamCtx, cancel := context.WithCancel(context.Background())
	stopOpen := context.AfterFunc(ctx, cancel)
	body, err := d.hr.openRangeStream(streamCtx, byteOffset)
	stopOpen()
	if err != nil {
		cancel()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return err
	}
	d.streamMu.Lock()
	d.streamCancel = cancel
	d.streamBody = body
	d.streamMu.Unlock()
	if err := ctx.Err(); err != nil {
		d.closeStream()
		return err
	}

	// Read an initial alignment chunk to sync cleanly to a valid MPEG Layer III frame.
	alignBuf := make([]byte, 16*1024)
	n, rerr := readAtMostWithContext(ctx, body, alignBuf)
	if rerr != nil && !errors.Is(rerr, io.EOF) {
		d.closeStream()
		return rerr
	}
	if n == 0 {
		d.closeStream()
		d.ring.reset(wantStart)
		d.cursorSamp = wantStart
		d.cursorValid = true
		d.cursorEOF = true
		return nil
	}

	syncOff := 0
	if byteOffset > d.meta.firstFrameOffset {
		off, _, ok := findMPEGFrameSync(alignBuf[:n], 0)
		if !ok {
			d.closeStream()
			return errors.New("could not sync MPEG frame after remote seek")
		}
		syncOff = off
	}

	// Wrap as a plain io.Reader (NOT io.Seeker) so go-mp3 never scans the whole file.
	reader := io.MultiReader(bytes.NewReader(alignBuf[syncOff:n]), &ctxCancelReader{r: body})
	dec, err := safeNewGoMP3Decoder(reader)
	if err != nil {
		d.closeStream()
		return err
	}
	rs, err := newMonoResampler(dec.SampleRate(), 2) // go-mp3 always outputs stereo S16LE
	if err != nil {
		d.closeStream()
		return err
	}

	d.dec = dec
	d.rs = rs
	d.cursorValid = true
	d.cursorEOF = false

	// Discard preroll frames used to warm up the MP3 bit reservoir.
	if prerollFrames > 0 {
		prerollOut := int64(prerollFrames) * int64(d.meta.samplesPerFrame) * targetSampleRate / int64(dec.SampleRate())
		d.cursorSamp = wantStart - prerollOut
		d.ring.reset(d.cursorSamp)
		if err := d.advanceSamples(ctx, prerollOut, nil); err != nil {
			d.closeStream()
			return err
		}
		d.cursorSamp = wantStart
		d.ring.reset(wantStart)
		return nil
	}

	d.cursorSamp = 0
	d.ring.reset(0)
	if skipDecodedOut > 0 {
		if err := d.advanceSamples(ctx, skipDecodedOut, nil); err != nil {
			d.closeStream()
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
		if n > 0 {
			aligned := n - (n % 4) // S16LE stereo = 4 bytes/frame
			nSamples := aligned / 2
			if cap(d.f32Scratch) < nSamples {
				d.f32Scratch = make([]float32, nSamples)
			}
			f32 := d.f32Scratch[:nSamples]
			for i := range nSamples {
				v := int16(binary.LittleEndian.Uint16(d.pcmScratch[i*2 : i*2+2]))
				f32[i] = float32(v) / 32768.0
			}
			outBuf = d.rs.push(outBuf[:0], f32)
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

func (d *remoteMP3Decoder) estimateByteOffset(startMs int64) int64 {
	if startMs <= 0 {
		return d.meta.firstFrameOffset
	}
	if d.meta.hasXingTOC && d.meta.durationMs > 0 && d.meta.audioBytes > 0 {
		pct := float64(startMs) * 100.0 / float64(d.meta.durationMs)
		if pct <= 0 {
			return d.meta.firstFrameOffset
		}
		if pct >= 100 {
			return d.meta.firstFrameOffset + d.meta.audioBytes
		}
		idx := int(pct)
		if idx > 99 {
			idx = 99
		}
		fa := float64(d.meta.xingTOC[idx])
		fb := 256.0
		if idx < 99 {
			fb = float64(d.meta.xingTOC[idx+1])
		}
		fx := fa + (fb-fa)*(pct-float64(idx))
		return d.meta.firstFrameOffset + int64((fx/256.0)*float64(d.meta.audioBytes))
	}
	if d.meta.audioBytes > 0 && d.meta.durationMs > 0 {
		off := d.meta.firstFrameOffset + (d.meta.audioBytes*startMs)/d.meta.durationMs
		if off > d.meta.firstFrameOffset+d.meta.audioBytes {
			return d.meta.firstFrameOffset + d.meta.audioBytes
		}
		return off
	}
	if d.meta.bitrateBps > 0 {
		return d.meta.firstFrameOffset + (startMs*d.meta.bitrateBps)/8000
	}
	return d.meta.firstFrameOffset
}

type ctxCancelReader struct {
	r io.Reader
}

func (c *ctxCancelReader) Read(p []byte) (int, error) {
	return c.r.Read(p)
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
			return i, h1, true
		}
		if h2, ok2 := parseMPEGHeader(b[next:]); ok2 && h2.sampleRate == h1.sampleRate && h2.mpeg1 == h1.mpeg1 {
			return i, h1, true
		}
	}
	return 0, mpegFrameHeader{}, false
}

func parseXingOrVBRI(frame []byte, hdr mpegFrameHeader, meta *mp3ProbeMeta) {
	// Xing/Info sits at 4 + sideInfoSize.
	xingOff := 4 + hdr.sideInfoSize
	if xingOff+8 <= len(frame) {
		tag := string(frame[xingOff : xingOff+4])
		if tag == "Xing" || tag == "Info" {
			if tag == "Xing" {
				meta.isVBR = true
			}
			flags := binary.BigEndian.Uint32(frame[xingOff+4 : xingOff+8])
			pos := xingOff + 8
			if flags&0x01 != 0 && pos+4 <= len(frame) {
				meta.totalFrames = int64(binary.BigEndian.Uint32(frame[pos : pos+4]))
				pos += 4
			}
			if flags&0x02 != 0 && pos+4 <= len(frame) {
				meta.audioBytes = int64(binary.BigEndian.Uint32(frame[pos : pos+4]))
				pos += 4
			}
			if flags&0x04 != 0 && pos+100 <= len(frame) {
				copy(meta.xingTOC[:], frame[pos:pos+100])
				meta.hasXingTOC = true
			}
			return
		}
	}
	// VBRI sits at fixed offset 36 from start of frame.
	if len(frame) >= 62 && string(frame[36:40]) == "VBRI" {
		meta.isVBR = true
		meta.audioBytes = int64(binary.BigEndian.Uint32(frame[46:50]))
		meta.totalFrames = int64(binary.BigEndian.Uint32(frame[50:54]))
	}
}
