// Package probe measures what this hardware actually does, so budgets and diagnoses rest on
// numbers instead of guesses (directive rule 1).
//
// It stays within the project's portability rule: no OS-specific code and no OS counters. Each probe
// runs a small workload and times it, so it measures the consequence of the hardware (throughput,
// latency) rather than asking the OS to describe it. Every probe takes its size or duration as a
// parameter; callers choose how much load to put on the machine.
//
// Each probe maps to a root-cause mechanism from the directive:
//
//	CPUScale  compute: single-thread speed, and how well it scales across cores
//	Sustain   thermal throttling: throughput decay under sustained all-core load
//	Memory    memory latency: sequential bandwidth vs random (cache-missing) access
//	Disk      disk I/O wait: sequential write throughput and fsync latency
package probe

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

const mb = 1 << 20

var sink atomic.Uint32

// xorshift is a tiny deterministic generator for filling buffers with incompressible data. Real
// data isn't zeros: zero pages get deduplicated or compressed by the OS and by some disks, which
// would make memory and disk look better than they are.
type xorshift uint64

func (x *xorshift) next() uint64 {
	v := uint64(*x)
	v ^= v << 13
	v ^= v >> 7
	v ^= v << 17
	*x = xorshift(v)
	return v
}

// Fill writes incompressible bytes into b.
func Fill(b []byte, seed uint64) {
	x := xorshift(seed | 1)
	i := 0
	for ; i+8 <= len(b); i += 8 {
		v := x.next()
		b[i], b[i+1], b[i+2], b[i+3] = byte(v), byte(v>>8), byte(v>>16), byte(v>>24)
		b[i+4], b[i+5], b[i+6], b[i+7] = byte(v>>32), byte(v>>40), byte(v>>48), byte(v>>56)
	}
	for ; i < len(b); i++ {
		b[i] = byte(x.next())
	}
}

// hashLoop hashes a 64 KiB block until stop closes, adding the bytes done to counter. The block
// fits in L2 on anything, so this measures compute, not memory.
func hashLoop(stop <-chan struct{}, counter *atomic.Int64) {
	block := make([]byte, 64<<10)
	Fill(block, 1)
	for {
		select {
		case <-stop:
			return
		default:
		}
		sum := sha256.Sum256(block)
		block[0] = sum[0] // keep the work live
		counter.Add(int64(len(block)))
	}
}

// secs returns d in seconds, floored at one millisecond. Some clocks (Windows runners) tick so
// coarsely that a short operation times as zero; dividing by that gives +Inf, which is not a
// measurement and cannot be written as JSON. With the floor, a rate from a too-short run is a
// lower bound instead.
func secs(d time.Duration) float64 {
	return max(d, time.Millisecond).Seconds()
}

// cpuRate runs threads hash loops for dur and returns total MB/s.
func cpuRate(dur time.Duration, threads int) float64 {
	var counter atomic.Int64
	stop := make(chan struct{})
	var wg sync.WaitGroup
	start := time.Now()
	for range threads {
		wg.Add(1)
		go func() { defer wg.Done(); hashLoop(stop, &counter) }()
	}
	time.Sleep(dur)
	close(stop)
	wg.Wait()
	return float64(counter.Load()) / mb / secs(time.Since(start))
}

// CPUResult is single-thread and all-thread compute throughput.
type CPUResult struct {
	Threads    int     `json:"threads"`
	SingleMBs  float64 `json:"single_mb_s"`
	AllMBs     float64 `json:"all_mb_s"`
	Scaling    float64 `json:"scaling"`    // all / single
	Efficiency float64 `json:"efficiency"` // scaling / threads: 1.0 = perfect
}

// CPUScale measures compute with one thread and with every logical CPU, each for dur in total.
//
// Each figure is the best of three bursts. Interference only lowers a rate, so the best burst is
// the cleanest reading. A single burst on one thread read anywhere from 1070 to 1940 MB/s on an
// idle laptop with fast and slow cores (2026-12-21), which made the scaling figure, and the
// "useful jobs" number derived from it, a matter of luck.
func CPUScale(dur time.Duration) CPUResult {
	r := CPUResult{Threads: runtime.NumCPU()}
	burst := max(dur/3, time.Millisecond)
	for range 3 {
		r.SingleMBs = max(r.SingleMBs, cpuRate(burst, 1))
	}
	for range 3 {
		r.AllMBs = max(r.AllMBs, cpuRate(burst, r.Threads))
	}
	if r.SingleMBs > 0 {
		r.Scaling = r.AllMBs / r.SingleMBs
		r.Efficiency = r.Scaling / float64(r.Threads)
	}
	return r
}

// SustainResult is throughput sampled over a sustained all-core run.
type SustainResult struct {
	Threads  int       `json:"threads"`
	Seconds  float64   `json:"seconds"`
	Samples  []float64 `json:"samples_mb_s"`
	FirstMBs float64   `json:"first_quarter_mb_s"`
	LastMBs  float64   `json:"last_quarter_mb_s"`
	DecayPct float64   `json:"decay_pct"` // positive = slower at the end
}

// Sustain loads threads for total, sampling throughput every interval. A machine that throttles
// under heat (or drops out of a turbo window) shows a lower last quarter than first quarter.
func Sustain(total, interval time.Duration, threads int) SustainResult {
	if interval <= 0 || interval > total {
		interval = total
	}
	var counter atomic.Int64
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for range threads {
		wg.Add(1)
		go func() { defer wg.Done(); hashLoop(stop, &counter) }()
	}
	res := SustainResult{Threads: threads}
	start := time.Now()
	last, lastT := int64(0), start
	for time.Since(start) < total {
		time.Sleep(interval)
		now, n := time.Now(), counter.Load()
		res.Samples = append(res.Samples, float64(n-last)/mb/secs(now.Sub(lastT)))
		last, lastT = n, now
	}
	close(stop)
	wg.Wait()
	res.Seconds = time.Since(start).Seconds()
	q := max(len(res.Samples)/4, 1)
	res.FirstMBs = mean(res.Samples[:q])
	res.LastMBs = mean(res.Samples[len(res.Samples)-q:])
	if res.FirstMBs > 0 {
		res.DecayPct = 100 * (res.FirstMBs - res.LastMBs) / res.FirstMBs
	}
	return res
}

func mean(v []float64) float64 {
	if len(v) == 0 {
		return 0
	}
	var s float64
	for _, x := range v {
		s += x
	}
	return s / float64(len(v))
}

// MemResult compares moving memory in order against chasing it at random.
type MemResult struct {
	MB          int     `json:"mb"`
	SeqGBs      float64 `json:"seq_copy_gb_s"`
	RandomNs    float64 `json:"random_access_ns"`
	SeqNs       float64 `json:"seq_access_ns"`
	RandomVsSeq float64 `json:"random_vs_seq"` // how much a cache miss costs relative to a streamed read
}

// Memory allocates sizeMB (twice, briefly, for the copy) and measures sequential copy bandwidth and
// the latency of dependent random reads. The random walk follows a single-cycle permutation, so each
// read depends on the previous one and the CPU can't prefetch or overlap them: it's the cost of a
// cache miss, which is what pointer-heavy work (compilers, interpreters) pays all day.
func Memory(sizeMB int) (MemResult, error) {
	if sizeMB < 1 {
		return MemResult{}, errors.New("memory probe needs at least 1 MB")
	}
	res := MemResult{MB: sizeMB}
	half := sizeMB * mb / 2
	src, dst := make([]byte, half), make([]byte, half)
	Fill(src, 2)
	start := time.Now()
	rounds := 0
	for time.Since(start) < 200*time.Millisecond || rounds < 2 {
		copy(dst, src)
		rounds++
	}
	res.SeqGBs = float64(rounds) * float64(half) / (1 << 30) / secs(time.Since(start))
	src, dst = nil, nil
	runtime.GC()

	n := sizeMB * mb / 4 // uint32 entries: half the footprint of uint64 indexes for the same span
	if uint64(n) > math.MaxUint32 {
		return res, errors.New("memory probe size too large")
	}
	perm := make([]uint32, n)
	for i := range perm {
		perm[i] = uint32(i)
	}
	// Sattolo's algorithm: a uniformly random permutation with exactly one cycle.
	x := xorshift(0x9E3779B97F4A7C15)
	for i := n - 1; i > 0; i-- {
		j := int(x.next() % uint64(i))
		perm[i], perm[j] = perm[j], perm[i]
	}
	// Each loop repeats until it has run long enough for a coarse clock (Windows ticks can be
	// ~0.5 ms) to time it, so a small probe size still gives a real number.
	const minTimed = 20 * time.Millisecond
	steps := min(n, 4<<20)
	idx, total := uint32(0), 0
	start = time.Now()
	for total == 0 || time.Since(start) < minTimed {
		for range steps {
			idx = perm[idx]
		}
		total += steps
	}
	res.RandomNs = float64(time.Since(start).Nanoseconds()) / float64(total)
	var sum uint32
	total = 0
	start = time.Now()
	for total == 0 || time.Since(start) < minTimed {
		for i := range steps {
			sum += perm[i]
		}
		total += steps
	}
	res.SeqNs = float64(time.Since(start).Nanoseconds()) / float64(total)
	sink.Store(idx + sum) // use both results so neither loop is optimized away
	if res.SeqNs > 0 {
		res.RandomVsSeq = res.RandomNs / res.SeqNs
	}
	return res, nil
}

// DiskResult is what one directory's storage did under a bounded write workload.
type DiskResult struct {
	Dir           string  `json:"dir"`
	MB            int     `json:"mb"`
	WriteMBs      float64 `json:"seq_write_mb_s"`       // includes the final fsync
	ReadCachedMBs float64 `json:"seq_read_cached_mb_s"` // served from the OS file cache, not the device
	FsyncMedianMs float64 `json:"fsync_median_ms"`
	FsyncP95Ms    float64 `json:"fsync_p95_ms"` // this and the median: of group averages on a clock with steps, see syncTimes
	FsyncSamples  int     `json:"fsync_samples"`
	Hint          string  `json:"hint"`
}

const (
	syncSpan = 10 * time.Millisecond // how long a group of writes runs on a coarse clock
	maxGroup = 4096                  // ends a group on a clock that does not move
)

// syncTimes returns n timings of one, in milliseconds.
//
// Where the clock moves in steps longer than one write takes, a write timed alone reads as zero or
// as a whole step, whatever it took. Windows is such a place: steps of 0.3 to 10 ms were seen where
// a write takes 0.55. So on a clock that shows steps, of any size, a timing is the average over a
// group of writes that runs for syncSpan or more, from one step to another. The writes counted are
// then off by less than one, or, where a write outlasts a step, the time by less than a step. One
// write that takes a step more than syncSpan fills a group. On a clock that shows no steps every write is timed alone.
func syncTimes(now func() time.Time, one func() error, n int) ([]float64, error) {
	coarse := false
	last := now()
	for range 8 { // two readings in a row that are the same: the clock has steps
		t := now()
		coarse = coarse || t.Equal(last)
		last = t
	}
	if coarse { // start at a step; the writes until then are not counted
		for range maxGroup {
			if err := one(); err != nil {
				return nil, err
			}
			if t := now(); t.After(last) {
				last = t
				break
			}
		}
	}
	out := make([]float64, 0, n)
	for range n {
		var took time.Duration
		writes := 0
		for {
			if err := one(); err != nil {
				return nil, err
			}
			writes++
			took = now().Sub(last)
			if !coarse || took >= syncSpan || writes == maxGroup {
				break
			}
		}
		last = last.Add(took)
		out = append(out, float64(took)/float64(writes)/float64(time.Millisecond))
	}
	return out, nil
}

// Disk writes sizeMB of incompressible data into a new file under dir, syncs it, reads it back, and
// takes fsyncs timings of a small synced 4 KiB write (syncTimes). The file is removed before
// returning.
//
// Limits, stated rather than hidden: the read-back comes from the OS file cache (a cold read would
// need the cache purged, which JunkMaxxer never does). Some systems acknowledge fsync before data
// reaches the medium (drive write caches; macOS without F_FULLFSYNC), which makes fsync look fast.
func Disk(dir string, sizeMB, fsyncs int) (DiskResult, error) {
	return diskBy(time.Now, dir, sizeMB, fsyncs)
}

// diskBy is Disk with the clock handed in.
func diskBy(now func() time.Time, dir string, sizeMB, fsyncs int) (res DiskResult, err error) {
	if sizeMB < 1 || fsyncs < 1 {
		return res, errors.New("disk probe needs at least 1 MB and 1 fsync")
	}
	res = DiskResult{Dir: dir, MB: sizeMB, FsyncSamples: fsyncs}
	f, err := os.CreateTemp(dir, "jm-disk-probe-*.bin")
	if err != nil {
		return res, err
	}
	path := f.Name()
	defer func() {
		f.Close()
		if rmErr := os.Remove(path); err == nil && rmErr != nil {
			err = rmErr
		}
	}()

	block := make([]byte, mb)
	Fill(block, 3)
	start := now()
	for i := range sizeMB {
		block[0] = byte(i) // vary blocks so dedup can't collapse them
		if _, err := f.Write(block); err != nil {
			return res, fmt.Errorf("write: %w", err)
		}
	}
	if err := f.Sync(); err != nil {
		return res, fmt.Errorf("sync: %w", err)
	}
	res.WriteMBs = float64(sizeMB) / secs(now().Sub(start))

	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return res, err
	}
	start = now()
	n, err := io.Copy(io.Discard, f)
	if err != nil {
		return res, fmt.Errorf("read: %w", err)
	}
	if n != int64(sizeMB)*mb {
		return res, fmt.Errorf("read back %d bytes, wrote %d", n, int64(sizeMB)*mb)
	}
	res.ReadCachedMBs = float64(sizeMB) / secs(now().Sub(start))

	small := block[:4096]
	wrote := 0
	lat, err := syncTimes(now, func() error {
		small[0] = byte(wrote)
		off := int64(wrote%sizeMB) * mb
		wrote++
		if _, err := f.WriteAt(small, off); err != nil {
			return fmt.Errorf("write: %w", err)
		}
		if err := f.Sync(); err != nil {
			return fmt.Errorf("sync: %w", err)
		}
		return nil
	}, fsyncs)
	if err != nil {
		return res, err
	}
	slices.Sort(lat)
	res.FsyncMedianMs = lat[len(lat)/2]
	res.FsyncP95Ms = lat[min(len(lat)*95/100, len(lat)-1)]
	res.Hint = diskHint(res.FsyncMedianMs)
	return res, nil
}

func diskHint(fsyncMs float64) string {
	switch {
	case fsyncMs >= 8:
		return "slow durable writes (rotational disk, USB/SD flash, or network storage are typical): avoid many small synced writes, prefer sequential and batched I/O"
	case fsyncMs >= 2:
		return "moderate durable-write latency (SATA SSD or a busy disk are typical)"
	default:
		return "fast durable writes (NVMe/SSD are typical, or the system acknowledges fsync from a write cache)"
	}
}

// Single returns one thread's hashing rate in MB/s over dur. It is the cheapest probe here: one
// core for dur. The background watcher uses it to notice the machine slowing down.
func Single(dur time.Duration) float64 { return cpuRate(dur, 1) }
