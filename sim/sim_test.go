package sim

import (
	"os"
	"strconv"
	"testing"
	"testing/synctest"
)

// TestSeeds runs SIM_SEEDS seeds (default 20, a quick check inside `make test`) starting at SIM_FROM, or only SEED when it is set:
// `make sim SEED=<n>` replays a failure exactly.
func TestSeeds(t *testing.T) {
	if os.Getenv("SIM_TRACE") != "" {
		Debug = os.Stderr
	}
	from, n := envInt(t, "SIM_FROM", 1), envInt(t, "SIM_SEEDS", 20)
	if s := os.Getenv("SEED"); s != "" {
		from, n = envInt(t, "SEED", 0), 1
	}
	for seed := from; seed < from+n; seed++ {
		var res Result
		var err error
		synctest.Test(t, func(t *testing.T) { res, err = Run(t.Context(), seed) })
		if err != nil {
			t.Fatalf("seed %d (%d devices, %d ops): %v\nreplay: make sim SEED=%d", seed, res.Devices, res.Ops, err, seed)
		}
		if n == 1 {
			t.Logf("seed %d: %d devices, %d ops, faults %v", seed, res.Devices, res.Ops, res.Faults)
		}
	}
}

// TestReplayIsExact runs seeds twice and compares every API call made.
func TestReplayIsExact(t *testing.T) {
	for seed := uint64(1); seed <= 3; seed++ {
		var a, b Result
		synctest.Test(t, func(t *testing.T) { a, _ = Run(t.Context(), seed) })
		synctest.Test(t, func(t *testing.T) { b, _ = Run(t.Context(), seed) })
		if a.Trace != b.Trace {
			t.Fatalf("seed %d: two runs made different calls", seed)
		}
	}
}

func envInt(t *testing.T, k string, def uint64) uint64 {
	s := os.Getenv(k)
	if s == "" {
		return def
	}
	v, err := strconv.ParseUint(s, 10, 64)
	if err != nil {
		t.Fatalf("%s=%q: %v", k, s, err)
	}
	return v
}
