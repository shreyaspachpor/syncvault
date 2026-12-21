package sim

import (
	"fmt"
	"os"
	"testing"
	"testing/synctest"
	"time"
)

// scenario is a scripted move conflict (S4): devices build a shared tree, go offline, make conflicting
// changes, and reconnect in a seeded order with the usual faults on. Every scenario ends with the same
// quiesce and invariant check as a random run, so a cycle, an orphan or a lost file fails it.
type scenario struct {
	name    string
	devices int
	setup   func(w *world) // dev0 builds the starting tree; it is synced to everyone before the split
	diverge func(w *world) // each device acts alone, offline
}

var scenarios = []scenario{
	{"swap-into-each-other", 2,
		func(w *world) { w.files(0, "A/a.txt", "B/b.txt") },
		func(w *world) { w.devs[0].rename("A", "B/A"); w.devs[1].rename("B", "A/B") }},
	{"three-cycle", 3,
		func(w *world) { w.files(0, "A/a.txt", "B/b.txt", "C/c.txt") },
		func(w *world) {
			w.devs[0].rename("A", "B/A")
			w.devs[1].rename("B", "C/B")
			w.devs[2].rename("C", "A/C")
		}},
	{"same-folder-two-parents", 3,
		func(w *world) { w.files(0, "X/x.txt", "P/p.txt", "Q/q.txt") },
		func(w *world) { w.devs[0].rename("X", "P/X"); w.devs[1].rename("X", "Q/X") }},
	{"move-into-deleted-parent", 2,
		func(w *world) { w.files(0, "X/x.txt", "P/p.txt") },
		func(w *world) { w.devs[0].rename("X", "P/X"); w.devs[1].remove("P") }},
	{"move-while-editing-inside", 2,
		func(w *world) { w.files(0, "A/a.txt", "A/s/deep.txt", "B/b.txt") },
		func(w *world) {
			w.devs[0].rename("A", "B/A")
			w.devs[1].write("A/a.txt")
			w.devs[1].write("A/s/new.txt")
		}},
	{"move-into-subtree-of-concurrently-moved", 3,
		func(w *world) { w.files(0, "A/s/a.txt", "B/b.txt", "C/c.txt") },
		func(w *world) {
			w.devs[0].rename("B", "A/s/B")
			w.devs[1].rename("A", "B/A")
			w.devs[2].rename("C", "A/C")
		}},
	{"moves-and-renames-interleaved", 3,
		func(w *world) { w.files(0, "A/a.txt", "B/b.txt", "C/c.txt") },
		func(w *world) {
			w.devs[0].rename("A", "A2")
			w.devs[0].rename("A2", "B/A2")
			w.devs[1].rename("B", "A/B")
			w.devs[1].rename("A/B", "A/B2")
			w.devs[2].rename("C", "B/C")
			w.devs[2].remove("B/b.txt")
		}},
}

// files has device i write the files (creating folders), then syncs everyone.
func (w *world) files(i int, ps ...string) {
	for _, p := range ps {
		w.devs[i].write(p)
	}
	w.settle()
}

// settle syncs every device with no faults, then turns faults back on.
func (w *world) settle() {
	if err := w.quiesce(); err != nil {
		panic(err)
	}
	for _, d := range w.devs {
		d.api.calm = false
	}
}

// rounds steps every online device a few times, as time passes. Offline devices are not stepped: the engine
// would burn its retries on failing calls, which the random runs already cover.
func (w *world) rounds(n int) {
	for range n {
		for _, d := range w.devs {
			if !d.offline {
				d.e.NotifyRemote(w.srv.Seq())
			}
		}
		for range 3 * len(w.devs) {
			if d := w.devs[w.rng.IntN(len(w.devs))]; !d.offline {
				_, _ = d.e.Step(w.ctx)
			}
		}
		time.Sleep(time.Duration(w.rng.IntN(4000)) * time.Millisecond)
	}
}

func runScenario(w *world, sc scenario) error {
	sc.setup(w)
	folders := w.srv.FolderIDs()
	for _, d := range w.devs {
		d.offline = true
	}
	sc.diverge(w)
	w.rounds(1 + w.rng.IntN(3)) // offline: every call fails, nothing syncs
	for _, i := range w.rng.Perm(len(w.devs)) {
		d := w.devs[i]
		d.offline = false
		w.note("USER %s back online", d.name)
		w.rounds(1 + w.rng.IntN(5))
		if w.rng.IntN(4) == 0 { // a crash in the middle of the merge
			w.faults["crashes"]++
			d.e.Close()
			_ = d.boot()
		}
	}
	if err := w.quiesce(); err != nil {
		return err
	}
	// A move that loses (a cycle) is undone, not turned into a delete and a new folder: unless a missed watcher
	// event or a crash made the engine fall back to that, every folder keeps its id and none is added.
	if sc.name != "move-into-deleted-parent" && w.faults["missed watcher events"] == 0 && w.faults["crashes"] == 0 {
		after := w.srv.FolderIDs()
		for id := range folders {
			if !after[id] {
				return fmt.Errorf("folder %s was deleted although the devices only moved it", id)
			}
		}
		if len(after) != len(folders) {
			return fmt.Errorf("%d folders became %d: a move was re-created as a new folder", len(folders), len(after))
		}
	}
	return w.check()
}

// cyclic names the scenarios whose moves must collide, so some of them are dropped.
var cyclic = map[string]bool{"swap-into-each-other": true, "three-cycle": true,
	"move-into-subtree-of-concurrently-moved": true, "moves-and-renames-interleaved": true}

func TestMoveScenarios(t *testing.T) {
	seeds := envInt(t, "SIM_SCENARIO_SEEDS", 60)
	if os.Getenv("SIM_TRACE") != "" {
		Debug = os.Stderr
	}
	for _, sc := range scenarios {
		t.Run(sc.name, func(t *testing.T) {
			cycles := 0
			defer func() {
				t.Logf("%d moves dropped as cycles over %d seeds", cycles, seeds)
				if cyclic[sc.name] && cycles == 0 && !t.Failed() {
					t.Error("the scenario never produced a cycle: it tests nothing")
				}
			}()
			for seed := firstSeed(t); seed <= seeds; seed++ {
				var err error
				synctest.Test(t, func(t *testing.T) {
					w, closeWorld, e := newWorld(t.Context(), seed, sc.devices)
					defer closeWorld()
					if err = e; err == nil {
						err = runScenario(w, sc)
						cycles += w.srv.Cycles
					}
				})
				if err != nil {
					t.Fatalf("%s seed %d: %v", sc.name, seed, err)
				}
			}
		})
	}
}

// firstSeed is 1, or SEED when set, so one failing seed can be replayed (SEED=6 SIM_SCENARIO_SEEDS=6).
func firstSeed(t *testing.T) uint64 { return envInt(t, "SEED", 1) }
