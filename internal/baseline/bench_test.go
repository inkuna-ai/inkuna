package baseline

import (
	"reflect"
	"strings"
	"testing"
)

// Each benchmark's runs become one result: the median, fastest, and slowest
// time, and the median allocations, under its name without the -N suffix.
func TestReadBenchmarksSummarizesEveryRun(t *testing.T) {
	t.Parallel()
	output := `goos: darwin
goarch: arm64
pkg: github.com/inkuna-ai/inkuna/internal/storage
cpu: Apple M3 Pro
BenchmarkAppendEvent-12    	   40000	     30000 ns/op	    1200 B/op	      21 allocs/op
BenchmarkAppendEvent-12    	   40000	     29000 ns/op	    1100 B/op	      21 allocs/op
BenchmarkAppendEvent-12    	   40000	     33000 ns/op	    1300 B/op	      23 allocs/op
PASS
ok  	github.com/inkuna-ai/inkuna/internal/storage	3.9s
pkg: github.com/inkuna-ai/inkuna/internal/planner
BenchmarkPlanEveryOwnFlow-12    	     200	    400000 ns/op	  434304 B/op	    2269 allocs/op
BenchmarkPlanEveryOwnFlow-12    	     200	    420000 ns/op	  434304 B/op	    2269 allocs/op
`
	got, cpu, err := ReadBenchmarks(strings.NewReader(output), module)
	if err != nil {
		t.Fatal(err)
	}
	if cpu != "Apple M3 Pro" {
		t.Errorf("cpu %q", cpu)
	}
	want := []Benchmark{
		{Package: "internal/planner", Name: "BenchmarkPlanEveryOwnFlow", Runs: 2, NsPerOp: Spread{Median: 410000, Min: 400000, Max: 420000}, SpreadPercent: 4.9, BytesPerOp: 434304, AllocsPerOp: 2269},
		{Package: "internal/storage", Name: "BenchmarkAppendEvent", Runs: 3, NsPerOp: Spread{Median: 30000, Min: 29000, Max: 33000}, SpreadPercent: 13.3, BytesPerOp: 1200, AllocsPerOp: 21},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v\nwant %+v", got, want)
	}
}

func TestReadBenchmarksRefusesOutputWithoutResults(t *testing.T) {
	t.Parallel()
	for name, output := range map[string]string{
		"no benchmarks":      "PASS\nok  \tgithub.com/inkuna-ai/inkuna/internal/diff\t1.1s\n",
		"no package":         "BenchmarkX-12 \t 10\t 5 ns/op\n",
		"no time":            "pkg: github.com/inkuna-ai/inkuna/internal/diff\nBenchmarkX-12 \t 10\t 5 B/op\n",
		"a value not number": "pkg: github.com/inkuna-ai/inkuna/internal/diff\nBenchmarkX-12 \t 10\t fast ns/op\n",
	} {
		if _, _, err := ReadBenchmarks(strings.NewReader(output), module); err == nil {
			t.Errorf("%s: read without an error", name)
		}
	}
}
