// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package platform

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"runtime"
	"runtime/metrics"
	"sync"
	"time"
)

var resourceStart = time.Now()
var resourceSample struct {
	sync.Mutex
	at   time.Time
	cpu  float64
	data map[string]any
}
var buildDigest = sync.OnceValue(func() string {
	name, e := os.Executable()
	if e != nil {
		return ""
	}
	f, e := os.Open(name)
	if e != nil {
		return ""
	}
	defer f.Close()
	h := sha256.New()
	if _, e = io.Copy(h, f); e != nil {
		return ""
	}
	return hex.EncodeToString(h.Sum(nil))
})

func ProgramDigest() string { return buildDigest() }

// CPU 以单个逻辑核为 100%，首次采样和无法读取的字段均省略。
func Resources() map[string]any {
	x := &resourceSample
	x.Lock()
	defer x.Unlock()
	now := time.Now()
	if now.Sub(x.at) < time.Second {
		return x.data
	}
	samples := []metrics.Sample{{Name: "/memory/classes/heap/objects:bytes"}, {Name: "/gc/cycles/total:gc-cycles"}, {Name: "/sched/pauses/total/gc:seconds"}}
	metrics.Read(samples)
	out := map[string]any{"at": now.Unix(), "started_at": resourceStart, "uptime_seconds": int64(time.Since(resourceStart).Seconds()), "goroutines": runtime.NumGoroutine(), "heap_bytes": samples[0].Value.Uint64(), "gc_count": samples[1].Value.Uint64(), "gomaxprocs": runtime.GOMAXPROCS(0)}
	if samples[2].Value.Kind() == metrics.KindFloat64Histogram {
		hist := samples[2].Value.Float64Histogram()
		var count uint64
		for _, v := range hist.Counts {
			count += v
		}
		if count > 0 {
			var cumulative uint64
			for i, v := range hist.Counts {
				cumulative += v
				if cumulative*100 >= count*95 {
					if i+1 < len(hist.Counts) {
						out["gc_p95_us"] = hist.Buckets[i+1] * 1e6
					}
					break
				}
			}
		}
	}
	cpu := osResources(out)
	if !x.at.IsZero() && cpu >= 0 && x.cpu >= 0 && cpu >= x.cpu {
		out["cpu_percent"] = (cpu - x.cpu) / now.Sub(x.at).Seconds() * 100
	}
	x.data, x.at, x.cpu = out, now, cpu
	return out
}
