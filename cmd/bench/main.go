// Benchmark for the tprg-db storage engine.
//
// It measures write and read throughput and latency of the core engine
// (WAL + memtable + cache + SSTables + LSM), once for each memtable backend.
// The token-bucket rate limiter is bypassed, because it sits in the engine layer above core.
//
// Run from the repository root:
//   go run ./cmd/bench                 (defaults: 50,000 ops, 100-byte values)
//   go run ./cmd/bench -n 200000 -v 256
package main

import (
	"flag"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"runtime/pprof"
	"sort"
	"time"

	"tprgdb/engine/core"
	externalconfiguration "tprgdb/engine/externalConfiguration"
)

type result struct {
	backend     string
	writeOps    float64
	readOps     float64
	writeP50    time.Duration
	writeP99    time.Duration
	readP50     time.Duration
	readP99     time.Duration
	notFound    int
	elapsedW    time.Duration
	elapsedR    time.Duration
}

func percentile(d []time.Duration, p float64) time.Duration {
	if len(d) == 0 {
		return 0
	}
	s := append([]time.Duration(nil), d...)
	sort.Slice(s, func(i, j int) bool { return s[i] < s[j] })
	idx := int(p * float64(len(s)-1))
	return s[idx]
}

func run(backend string, n, valueSize int, seed int64) (result, error) {
	dbName := "bench_" + backend
	// Start from an empty database every time.
	_ = os.RemoveAll(filepath.Join("dbs", dbName))

	cfg := new(externalconfiguration.ExternalConfiguration)
	cfg.Memtable.DataStructure = backend
	cfg.Validate(dbName)

	c, err := core.NewCore(cfg, dbName)
	if err != nil {
		return result{}, err
	}
	defer c.Shutdown()

	rng := rand.New(rand.NewSource(seed))
	keys := make([]string, n)
	for i := range keys {
		keys[i] = fmt.Sprintf("key%010d", rng.Int63n(1_000_000_000))
	}
	value := make([]byte, valueSize)
	for i := range value {
		value[i] = byte('a' + i%26)
	}

	// Writes (random key order).
	wl := make([]time.Duration, n)
	start := time.Now()
	for i, k := range keys {
		t := time.Now()
		if err := c.Set(k, value); err != nil {
			return result{}, fmt.Errorf("set %s: %w", k, err)
		}
		wl[i] = time.Since(t)
	}
	elapsedW := time.Since(start)

	// Random point reads of existing keys (mostly served from SSTables, cache holds 1024 items).
	rl := make([]time.Duration, n)
	notFound := 0
	start = time.Now()
	for i := 0; i < n; i++ {
		k := keys[rng.Intn(n)]
		t := time.Now()
		item, err := c.Get(k)
		rl[i] = time.Since(t)
		if err != nil {
			return result{}, fmt.Errorf("get %s: %w", k, err)
		}
		if item == nil {
			notFound++
		}
	}
	elapsedR := time.Since(start)

	return result{
		backend:  backend,
		writeOps: float64(n) / elapsedW.Seconds(),
		readOps:  float64(n) / elapsedR.Seconds(),
		writeP50: percentile(wl, 0.50),
		writeP99: percentile(wl, 0.99),
		readP50:  percentile(rl, 0.50),
		readP99:  percentile(rl, 0.99),
		notFound: notFound,
		elapsedW: elapsedW,
		elapsedR: elapsedR,
	}, nil
}

func main() {
	n := flag.Int("n", 50000, "number of writes and reads per backend")
	v := flag.Int("v", 100, "value size in bytes")
	seed := flag.Int64("seed", 42, "random seed")
	flag.Parse()
	if pf := os.Getenv("BENCH_PROFILE"); pf != "" {
		f, _ := os.Create(pf)
		pprof.StartCPUProfile(f)
		defer pprof.StopCPUProfile()
	}

	backends := []string{
		externalconfiguration.HASHMAP,
		externalconfiguration.SKIPLIST,
		externalconfiguration.BTREE,
	}

	fmt.Printf("tprg-db benchmark: %d ops per backend, %d-byte values, default config\n\n", *n, *v)
	fmt.Printf("%-9s %12s %10s %10s %12s %10s %10s %9s\n",
		"memtable", "writes/s", "w p50", "w p99", "reads/s", "r p50", "r p99", "missing")
	for _, b := range backends {
		r, err := run(b, *n, *v, *seed)
		if err != nil {
			fmt.Fprintf(os.Stderr, "%s: %v\n", b, err)
			continue
		}
		fmt.Printf("%-9s %12.0f %10s %10s %12.0f %10s %10s %9d\n",
			r.backend, r.writeOps, r.writeP50.Round(time.Microsecond), r.writeP99.Round(time.Microsecond),
			r.readOps, r.readP50.Round(time.Microsecond), r.readP99.Round(time.Microsecond), r.notFound)
	}
	fmt.Println("\n'missing' should be 0: every key that was read had been written before.")
}
