//go:build linux

package hardware

import (
	"bufio"
	"fmt"
	"io"
	"math"
	"os"
	"strconv"
	"strings"
	"time"
)

func sampleSystemStatus(now time.Time, prev *cpuSample) (SystemStatus, *cpuSample, error) {
	cur, err := readProcStat()
	if err != nil {
		return SystemStatus{}, prev, err
	}
	totalBytes, availBytes, err := readProcMeminfo()
	if err != nil {
		return SystemStatus{}, &cur, err
	}
	var cpuPct int64
	if prev != nil && cur.total > prev.total {
		dTotal := cur.total - prev.total
		dIdle := uint64(0)
		if cur.idle > prev.idle {
			dIdle = cur.idle - prev.idle
		}
		if dIdle > dTotal {
			dIdle = dTotal
		}
		pct := float64(dTotal-dIdle) / float64(dTotal) * 100
		if pct < 0 {
			pct = 0
		} else if pct > 100 {
			pct = 100
		}
		cpuPct = int64(math.Round(pct))
	}
	var usedBytes uint64
	if totalBytes > availBytes {
		usedBytes = totalBytes - availBytes
	}
	var memUsedPct float64
	if totalBytes > 0 {
		memUsedPct = round1(float64(usedBytes) / float64(totalBytes) * 100)
	}
	const mib = 1024 * 1024
	return SystemStatus{
		CPUPercent:        cpuPct,
		MemoryUsedPercent: memUsedPct,
		MemoryUsedMB:      round1(float64(usedBytes) / mib),
		MemoryFreeMB:      round1(float64(availBytes) / mib),
		Timestamp:         now.UTC(),
	}, &cur, nil
}

func readProcStat() (cpuSample, error) {
	f, err := os.Open("/proc/stat")
	if err != nil {
		return cpuSample{}, err
	}
	defer func() { _ = f.Close() }()
	return parseProcStat(f)
}

func parseProcStat(r io.Reader) (cpuSample, error) {
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		line := sc.Text()
		if !strings.HasPrefix(line, "cpu ") {
			continue
		}
		fields := strings.Fields(line)[1:]
		if len(fields) < 4 {
			return cpuSample{}, fmt.Errorf("short /proc/stat cpu line")
		}
		var vals []uint64
		for _, field := range fields {
			v, err := strconv.ParseUint(field, 10, 64)
			if err != nil {
				return cpuSample{}, err
			}
			vals = append(vals, v)
		}
		var total uint64
		for _, v := range vals {
			total += v
		}
		// fields: user, nice, system, idle, [iowait, irq, softirq, steal, ...]
		idle := vals[3]
		if len(vals) > 4 {
			idle += vals[4]
		}
		return cpuSample{total: total, idle: idle}, nil
	}
	if err := sc.Err(); err != nil {
		return cpuSample{}, err
	}
	return cpuSample{}, fmt.Errorf("/proc/stat missing cpu line")
}

func readProcMeminfo() (totalBytes, availBytes uint64, err error) {
	f, err := os.Open("/proc/meminfo")
	if err != nil {
		return 0, 0, err
	}
	defer func() { _ = f.Close() }()
	return parseProcMeminfo(f)
}

func parseProcMeminfo(r io.Reader) (totalBytes, availBytes uint64, err error) {
	var memTotal, memAvail, memFree, buffers, cached uint64
	var hasTotal, hasAvail bool
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		key, rest, ok := strings.Cut(sc.Text(), ":")
		if !ok {
			continue
		}
		fields := strings.Fields(rest)
		if len(fields) == 0 {
			continue
		}
		kb, parseErr := strconv.ParseUint(fields[0], 10, 64)
		if parseErr != nil {
			continue
		}
		b := kb * 1024
		switch key {
		case "MemTotal":
			memTotal, hasTotal = b, true
		case "MemAvailable":
			memAvail, hasAvail = b, true
		case "MemFree":
			memFree = b
		case "Buffers":
			buffers = b
		case "Cached":
			cached = b
		}
	}
	if err := sc.Err(); err != nil {
		return 0, 0, err
	}
	if !hasTotal {
		return 0, 0, fmt.Errorf("/proc/meminfo missing MemTotal")
	}
	if !hasAvail {
		memAvail = memFree + buffers + cached
	}
	return memTotal, memAvail, nil
}
