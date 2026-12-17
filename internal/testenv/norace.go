//go:build !race

// Package testenv tells tests about the way they were built.
package testenv

// Race is true when the tests are built with the race detector.
const Race = false
