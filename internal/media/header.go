// Package media shares bounded response checks between streaming and downloads.
package media

import (
	"bytes"
	"strconv"
	"strings"
)

type ContentRange struct {
	Start int64
	End   int64
	Total int64 // -1 when "*"
}

func ParseContentRange(header string) (ContentRange, bool) {
	// RFC 9110 format: "bytes <start>-<end>/<total|*>"
	header = strings.TrimSpace(header)
	if len(header) < 6 || !strings.EqualFold(header[:6], "bytes ") {
		return ContentRange{}, false
	}
	rest := strings.TrimSpace(header[6:])
	rangePart, totalPart, ok := strings.Cut(rest, "/")
	if !ok {
		return ContentRange{}, false
	}
	startStr, endStr, ok := strings.Cut(strings.TrimSpace(rangePart), "-")
	if !ok {
		return ContentRange{}, false
	}
	start, err1 := strconv.ParseInt(strings.TrimSpace(startStr), 10, 64)
	end, err2 := strconv.ParseInt(strings.TrimSpace(endStr), 10, 64)
	if err1 != nil || err2 != nil || start < 0 || end < start {
		return ContentRange{}, false
	}
	totalPart = strings.TrimSpace(totalPart)
	var total int64
	if totalPart == "*" {
		total = -1
	} else {
		t, err := strconv.ParseInt(totalPart, 10, 64)
		if err != nil || t <= 0 || end >= t {
			return ContentRange{}, false
		}
		total = t
	}
	return ContentRange{Start: start, End: end, Total: total}, true
}

// LooksLikeErrorMarkup recognizes common HTML and XML error pages.
// The relay may have only seven bytes buffered when a live stream starts.
func LooksLikeErrorMarkup(head []byte) bool {
	head = bytes.TrimSpace(bytes.TrimPrefix(head, []byte{0xef, 0xbb, 0xbf}))
	if len(head) == 0 || head[0] != '<' {
		return false
	}
	lower := bytes.ToLower(head[:min(7, len(head))])
	return bytes.HasPrefix(lower, []byte("<!docty")) ||
		bytes.HasPrefix(lower, []byte("<html")) ||
		bytes.HasPrefix(lower, []byte("<?xml")) ||
		bytes.HasPrefix(lower, []byte("<error"))
}

func LooksLikeAudioHeader(b []byte) bool {
	if len(b) >= 3 && bytes.HasPrefix(b, []byte("ID3")) { // MP3 with ID3v2
		return true
	}
	if len(b) >= 2 && b[0] == 0xff && (b[1]&0xe0) == 0xe0 { // MP3 / ADTS AAC frame sync
		return true
	}
	if len(b) >= 4 && (bytes.HasPrefix(b, []byte("OggS")) || bytes.HasPrefix(b, []byte("fLaC")) || bytes.HasPrefix(b, []byte("RIFF"))) {
		return true
	}
	if len(b) >= 8 && bytes.Equal(b[4:8], []byte("ftyp")) { // M4A / MP4 / 3GP
		return true
	}
	if len(b) >= 4 && bytes.HasPrefix(b, []byte{0x1a, 0x45, 0xdf, 0xa3}) { // WebM / Matroska
		return true
	}
	if len(b) >= 4 && bytes.HasPrefix(b, []byte("FORM")) { // AIFF
		return true
	}
	return false
}
