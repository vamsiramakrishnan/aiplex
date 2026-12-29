//go:build !race

package api

// raceDetector is true when the tests run with -race, which allocates more.
const raceDetector = false
