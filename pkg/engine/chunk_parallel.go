package engine

// chunk_parallel.go — the chunks of one extent processed on several
// cores.
//
// The columnar paths scan extents in parallel, one goroutine per
// extent, and each extent's chunks in order. A table held in a few
// large extents (one bulk .set-or-append writes one extent) then runs
// on a few cores however many the machine has: a 171,000-row vector
// table in one extent scored on about 3.5 of 32. This is gokql's side
// of ADX's advice to keep at least one shard per processor. Here the
// extent's iterator reads chunks in order on the calling goroutine and
// hands each to a worker that decodes and evaluates it; vortex builds
// every chunk's arrays afresh from read-only buffers, so a chunk can
// be processed while the next is read.

import (
	"runtime"
	"sync"
	"sync/atomic"

	vortex "github.com/LaurieRhodes/vortex-go"
)

// chunkWorkersFor returns how many workers each of extentWorkers
// concurrently scanned extents may use for its chunks: the cores left
// over, at least one.
func chunkWorkersFor(extentWorkers int) int {
	if extentWorkers < 1 {
		extentWorkers = 1
	}
	w := runtime.NumCPU() / extentWorkers
	if w < 1 {
		w = 1
	}
	return w
}

// scanChunksParallel calls fn for every chunk of iter, with the chunk's
// position in the extent, on up to workers goroutines (worker numbers
// 0..workers-1). The first error stops reading further chunks and is
// returned; chunks already handed out finish.
func scanChunksParallel(iter *vortex.ScanIterator, workers int,
	fn func(worker, chunkIdx int, chunk *vortex.ScanResult) error) error {

	type job struct {
		idx   int
		chunk *vortex.ScanResult
	}
	jobs := make(chan job)
	errs := make([]error, workers)
	var failed atomic.Bool
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for j := range jobs {
				if errs[w] != nil {
					continue
				}
				if err := fn(w, j.idx, j.chunk); err != nil {
					errs[w] = err
					failed.Store(true)
				}
			}
		}(w)
	}
	idx := 0
	for !failed.Load() && iter.Next() {
		jobs <- job{idx, iter.Result()}
		idx++
	}
	close(jobs)
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return iter.Err()
}
