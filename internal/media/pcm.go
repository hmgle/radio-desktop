package media

import (
	"encoding/binary"
	"math"
	"unsafe"
)

var isLittleEndian = func() bool {
	var v uint16 = 1
	return *(*byte)(unsafe.Pointer(&v)) == 1
}()

// Float32sToLEBytes writes src into dst (growing if needed) as little-endian
// IEEE-754 float32 bytes. On little-endian CPUs with sanitize=false this is a
// single memcpy; when sanitize=true, non-finite values are replaced with 0.
func Float32sToLEBytes(dst []byte, src []float32, sanitize bool) []byte {
	need := len(src) * 4
	if cap(dst) < need {
		dst = make([]byte, need)
	} else {
		dst = dst[:need]
	}
	if len(src) == 0 {
		return dst
	}
	if isLittleEndian {
		if !sanitize {
			copy(dst, unsafe.Slice((*byte)(unsafe.Pointer(&src[0])), need))
			return dst
		}
		allFinite := true
		for _, s := range src {
			if s-s != 0 {
				allFinite = false
				break
			}
		}
		if allFinite {
			copy(dst, unsafe.Slice((*byte)(unsafe.Pointer(&src[0])), need))
			return dst
		}
	}
	for i, s := range src {
		if sanitize && s-s != 0 {
			s = 0
		}
		binary.LittleEndian.PutUint32(dst[i*4:i*4+4], math.Float32bits(s))
	}
	return dst
}

// Float32sAsLEBytes returns a read-only little-endian byte slice of src with
// zero copies on little-endian CPUs (allocates a converted copy on big-endian).
func Float32sAsLEBytes(src []float32) []byte {
	if len(src) == 0 {
		return nil
	}
	if isLittleEndian {
		return unsafe.Slice((*byte)(unsafe.Pointer(&src[0])), len(src)*4)
	}
	return Float32sToLEBytes(nil, src, false)
}

// LEBytesToFloat32s decodes little-endian float32 bytes into dst (growing if
// needed) and reports whether every decoded sample is finite (no NaN or ±Inf).
func LEBytesToFloat32s(dst []float32, raw []byte) ([]float32, bool) {
	n := len(raw) / 4
	if cap(dst) < n {
		dst = make([]float32, n)
	} else {
		dst = dst[:n]
	}
	if n == 0 {
		return dst, true
	}
	if isLittleEndian {
		copy(unsafe.Slice((*byte)(unsafe.Pointer(&dst[0])), n*4), raw[:n*4])
		for _, v := range dst {
			if v-v != 0 {
				return dst, false
			}
		}
		return dst, true
	}
	for i := range n {
		v := math.Float32frombits(binary.LittleEndian.Uint32(raw[i*4 : i*4+4]))
		if v-v != 0 {
			return dst, false
		}
		dst[i] = v
	}
	return dst, true
}
