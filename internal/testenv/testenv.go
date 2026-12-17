package testenv

import "testing"

// SkipWasmUnderRace skips a test whose point depends on WebAssembly speed
// under a wall-clock limit. The race detector instruments wazero's compiler
// and runtime and makes them many times slower, so the limits fire; the plain
// run covers these tests.
func SkipWasmUnderRace(t testing.TB) {
	t.Helper()
	if Race {
		t.Skip("wasm under the race detector is too slow for wall-clock limits; covered by the non-race run")
	}
}

// Scale multiplies v (a duration, a size) by factor when the race detector is
// on, and returns it as it is otherwise.
func Scale[T ~int | ~int64 | ~uint64](v, factor T) T {
	if Race {
		return v * factor
	}
	return v
}
