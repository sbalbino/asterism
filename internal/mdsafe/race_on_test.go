//go:build race

package mdsafe

// raceOn: the race detector slows the render about tenfold, so the tests of
// time and allocation only check the size of the output.
const raceOn = true
