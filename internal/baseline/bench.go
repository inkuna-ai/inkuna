package baseline

import (
	"bufio"
	"fmt"
	"io"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// Benchmark is one benchmark's results over every run of it: latency per
// operation, and the allocations that are its cost in memory.
type Benchmark struct {
	Package string `json:"package"`
	Name    string `json:"name"`
	Runs    int    `json:"runs"`
	// NsPerOp is the median, fastest, and slowest run's time per operation.
	NsPerOp Spread `json:"nsPerOp"`
	// SpreadPercent is how far apart the fastest and slowest runs were, as
	// a percentage of the median: the noise a threshold must allow.
	SpreadPercent float64 `json:"spreadPercent"`
	BytesPerOp    float64 `json:"bytesPerOp"`
	AllocsPerOp   float64 `json:"allocsPerOp"`
}

// Spread is a median with the smallest and largest value.
type Spread struct {
	Median float64 `json:"median"`
	Min    float64 `json:"min"`
	Max    float64 `json:"max"`
}

// The -N go test appends to a benchmark's name is GOMAXPROCS, which the
// baseline records with the machine instead.
var procsSuffix = regexp.MustCompile(`-\d+$`)

// ReadBenchmarks reads go test -bench -benchmem output, run with -count, into
// one result per benchmark, sorted by package and name, and the CPU go test
// named.
func ReadBenchmarks(output io.Reader, module string) ([]Benchmark, string, error) {
	type sample struct{ ns, bytes, allocs float64 }
	samples := map[[2]string][]sample{}
	var cpu, pkg string
	scanner := bufio.NewScanner(output)
	for scanner.Scan() {
		line := scanner.Text()
		switch {
		case strings.HasPrefix(line, "cpu: "):
			cpu = strings.TrimSpace(strings.TrimPrefix(line, "cpu: "))
		case strings.HasPrefix(line, "pkg: "):
			pkg = relativePackage(strings.TrimSpace(strings.TrimPrefix(line, "pkg: ")), module)
		case strings.HasPrefix(line, "Benchmark"):
			fields := strings.Fields(line)
			// Name, iterations, then value-unit pairs.
			if len(fields) < 4 || len(fields)%2 != 0 {
				return nil, "", fmt.Errorf("malformed benchmark line %q", line)
			}
			var next sample
			found := false
			for index := 2; index < len(fields); index += 2 {
				value, err := strconv.ParseFloat(fields[index], 64)
				if err != nil {
					return nil, "", fmt.Errorf("malformed benchmark line %q", line)
				}
				switch fields[index+1] {
				case "ns/op":
					next.ns, found = value, true
				case "B/op":
					next.bytes = value
				case "allocs/op":
					next.allocs = value
				}
			}
			if !found {
				return nil, "", fmt.Errorf("benchmark line %q has no ns/op", line)
			}
			if pkg == "" {
				return nil, "", fmt.Errorf("benchmark line %q comes before any pkg line", line)
			}
			key := [2]string{pkg, procsSuffix.ReplaceAllString(fields[0], "")}
			samples[key] = append(samples[key], next)
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, "", err
	}
	if len(samples) == 0 {
		return nil, "", fmt.Errorf("the output has no benchmark results")
	}
	result := make([]Benchmark, 0, len(samples))
	for key, runs := range samples {
		pick := func(value func(sample) float64) []float64 {
			values := make([]float64, len(runs))
			for index, run := range runs {
				values[index] = value(run)
			}
			slices.Sort(values)
			return values
		}
		ns := pick(func(run sample) float64 { return run.ns })
		entry := Benchmark{
			Package: key[0], Name: key[1], Runs: len(runs),
			NsPerOp:     Spread{Median: round(median(ns), 0), Min: ns[0], Max: ns[len(ns)-1]},
			BytesPerOp:  round(median(pick(func(run sample) float64 { return run.bytes })), 0),
			AllocsPerOp: round(median(pick(func(run sample) float64 { return run.allocs })), 0),
		}
		if entry.NsPerOp.Median > 0 {
			entry.SpreadPercent = round(100*(entry.NsPerOp.Max-entry.NsPerOp.Min)/entry.NsPerOp.Median, 1)
		}
		result = append(result, entry)
	}
	sort.Slice(result, func(i, j int) bool {
		if result[i].Package != result[j].Package {
			return result[i].Package < result[j].Package
		}
		return result[i].Name < result[j].Name
	})
	return result, cpu, nil
}

// median of sorted values.
func median(sorted []float64) float64 {
	middle := len(sorted) / 2
	if len(sorted)%2 == 1 {
		return sorted[middle]
	}
	return (sorted[middle-1] + sorted[middle]) / 2
}
