package engine

import (
	"fmt"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/dop251/goja"
)

// The simulator draws its luck from Math.random: the machines' health when a company loads, each
// breakdown, each repair's length, each delivery. A test of how a plant behaves over hours would
// then pass or fail on a coin toss (a fridge breaking down again the hour after its repair, a
// line a few units short of its quota). Tests run on a seeded generator instead, the same luck
// on every run. SF_ENGINE_SEED tries another seed, to check a test holds beyond the one it is
// run with.
//
// A seed alone is not enough: a plant is warmed up to the time of day when it is built (the
// guests already in a shop at that hour), and how many draws that takes depends on the hour.
// The engine's Date.now starts at a fixed moment instead and goes on with the real time from
// there, so what is fresh and what has gone stale still follows the clock.

// testStart is the moment an engine under test is built at: after every plant clock a test
// sets, as the real time is after the clock of a plant restored from a save.
var testStart = time.Date(2027, 1, 5, 10, 0, 0, 0, time.FixedZone("CST", 8*3600))

func testSeed() uint32 {
	if n, err := strconv.ParseUint(os.Getenv("SF_ENGINE_SEED"), 10, 32); err == nil {
		return uint32(n)
	}
	return 7
}

// seededOffline is an offline engine whose Math.random is a seeded generator from before the
// companies load.
func seededOffline(t *testing.T) *Engine {
	t.Helper()
	e := seeded(t)
	e.offline = true
	return e
}

// seeded is an engine on the seeded generator and the fixed start.
func seeded(t *testing.T) *Engine {
	t.Helper()
	if _, err := os.Stat("js/engine.js"); err != nil {
		t.Skip("engine bundle not built (npm run build:engine)")
	}
	e, err := build(discard(), func(vm *goja.Runtime) error {
		_, err := vm.RunString(fmt.Sprintf(`Date.now = (function (real) {
  const start = real();
  return function () { return %d + (real() - start); };
})(Date.now);
Math.random = (function (a) {
  return function () {
    a = (a + 0x6d2b79f5) >>> 0;
    let t = a;
    t = Math.imul(t ^ (t >>> 15), t | 1);
    t ^= t + Math.imul(t ^ (t >>> 7), t | 61);
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
})(%d);`, testStart.UnixMilli(), testSeed()))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return e
}
