package recall

import (
	"encoding/binary"
	"math"
)

// Vec is a quantized unit vector: v[i] ≈ Q[i] * Scale.
type Vec struct {
	Q     []int8
	Scale float32
}

// quantize maps a float vector to int8 with one scale (its largest
// magnitude over 127), after scaling it to unit length.
func quantize(v []float32) Vec {
	v = normalize(v)
	var peak float32
	for _, x := range v {
		peak = max(peak, float32(math.Abs(float64(x))))
	}
	out := Vec{Q: make([]int8, len(v))}
	if peak == 0 {
		return out
	}
	out.Scale = peak / 127
	for i, x := range v {
		out.Q[i] = int8(math.Round(float64(x / out.Scale)))
	}
	return out
}

// dot is the cosine of two quantized unit vectors.
func dot(a, b Vec) float32 {
	if len(a.Q) != len(b.Q) {
		return -2
	}
	var s int32
	q, r := a.Q, b.Q[:len(a.Q)]
	for i := range q {
		s += int32(q[i]) * int32(r[i])
	}
	return float32(s) * a.Scale * b.Scale
}

// encode stores a Vec as its scale (4 bytes, little-endian float32) then
// the int8 values.
func encode(v Vec) []byte {
	out := make([]byte, 4+len(v.Q))
	binary.LittleEndian.PutUint32(out, math.Float32bits(v.Scale))
	for i, x := range v.Q {
		out[4+i] = byte(x)
	}
	return out
}

func decode(b []byte) Vec {
	if len(b) < 4 {
		return Vec{}
	}
	v := Vec{Scale: math.Float32frombits(binary.LittleEndian.Uint32(b)), Q: make([]int8, len(b)-4)}
	for i, x := range b[4:] {
		v.Q[i] = int8(x)
	}
	return v
}

// normalize scales v to unit length, so a dot product is a cosine.
func normalize(v []float32) []float32 {
	var s float64
	for _, x := range v {
		s += float64(x) * float64(x)
	}
	if s == 0 {
		return v
	}
	inv := float32(1 / math.Sqrt(s))
	out := make([]float32, len(v))
	for i, x := range v {
		out[i] = x * inv
	}
	return out
}
