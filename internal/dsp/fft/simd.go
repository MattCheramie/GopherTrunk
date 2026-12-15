//go:build arm64 || amd64

package fft

// simdFloat32 says whether the go-fft library runs its float32 passes in
// assembly on this architecture (NEON on arm64, AVX2 on amd64, chosen at
// run time). Where it does, Plan32 takes every size from the library.
const simdFloat32 = true
