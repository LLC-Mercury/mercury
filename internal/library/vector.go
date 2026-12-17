package library

import (
	"encoding/binary"
	"math"
	"math/bits"
)

// Vectors are stored compactly: the normalized embedding as int8 with one
// float scale (cosine stays within about 1%), plus one sign bit per
// dimension. Search compares sign bits first (Hamming distance is a
// popcount, 100k passages take a few milliseconds and ~13 MB of RAM for
// 1024 dimensions), then rescores the best candidates with the int8 values.

// quantize normalizes v and returns its int8 form, scale and sign bits.
func quantize(v []float32) (q []byte, scale float32, signs []byte) {
	var norm float64
	for _, x := range v {
		norm += float64(x) * float64(x)
	}
	norm = math.Sqrt(norm)
	if norm == 0 {
		norm = 1
	}
	var maxAbs float64
	for _, x := range v {
		maxAbs = max(maxAbs, math.Abs(float64(x)/norm))
	}
	if maxAbs == 0 {
		maxAbs = 1
	}
	q = make([]byte, len(v))
	signs = make([]byte, (len(v)+63)/64*8)
	words := make([]uint64, len(signs)/8)
	for i, x := range v {
		f := float64(x) / norm
		q[i] = byte(int8(math.Round(f / maxAbs * 127))) //nolint:gosec // vector packing: deliberate reinterpretation of the byte
		if f > 0 {
			words[i/64] |= 1 << (i % 64)
		}
	}
	for i, w := range words {
		binary.LittleEndian.PutUint64(signs[i*8:], w)
	}
	return q, float32(maxAbs / 127), signs
}

// normalize returns v scaled to unit length.
func normalize(v []float32) []float32 {
	var norm float64
	for _, x := range v {
		norm += float64(x) * float64(x)
	}
	norm = math.Sqrt(norm)
	out := make([]float32, len(v))
	if norm == 0 {
		return out
	}
	for i, x := range v {
		out[i] = float32(float64(x) / norm)
	}
	return out
}

// cosine of a unit float vector and a stored int8 vector.
func cosine(query []float32, q []byte, scale float32) float32 {
	n := min(len(query), len(q))
	var s float32
	for i := 0; i < n; i++ {
		s += query[i] * float32(int8(q[i])) //nolint:gosec // vector packing: deliberate reinterpretation of the byte
	}
	return s * scale
}

func signWords(v []float32) []uint64 {
	w := make([]uint64, (len(v)+63)/64)
	for i, x := range v {
		if x > 0 {
			w[i/64] |= 1 << (i % 64)
		}
	}
	return w
}

func hamming(a, b []uint64) int {
	d := 0
	for i := range a {
		d += bits.OnesCount64(a[i] ^ b[i])
	}
	return d
}
