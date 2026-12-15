//go:build !arm64 && !amd64

package fft

// simdFloat32 is false where the go-fft library's float32 passes are plain
// Go (32-bit ARM and x86 among them). Plan32 then serves power-of-two sizes
// with the in-tree radix-2 transform; see radix2.
const simdFloat32 = false
