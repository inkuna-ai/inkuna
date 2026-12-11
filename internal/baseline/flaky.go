package baseline

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
)

// FlakyTest is a test known to fail now and then and pass when run again.
// baseline/flaky.json lists them by hand, from the issues filed for them
// and the rerun reports of main's CI runs.
type FlakyTest struct {
	Test    string `json:"test"`
	Package string `json:"package"`
	// Platforms are where it was seen failing: Linux, macOS, or Windows.
	Platforms []string `json:"platforms"`
	Issue     int      `json:"issue"`
	// Seen are the runs it failed in: a CI run's URL, or how a local run
	// was made.
	Seen []string `json:"seen"`
	// Failure is the line it failed with.
	Failure string `json:"failure"`
}

// ReadFlaky reads baseline/flaky.json, refusing keys it does not know and
// entries that leave a field empty.
func ReadFlaky(path string) ([]FlakyTest, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read the flaky tests: %w", err)
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var tests []FlakyTest
	if err := decoder.Decode(&tests); err != nil {
		return nil, fmt.Errorf("read the flaky tests: %w", err)
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("read the flaky tests: more than one JSON value")
	}
	for index, test := range tests {
		if test.Test == "" || test.Package == "" || len(test.Platforms) == 0 || test.Issue <= 0 || len(test.Seen) == 0 || test.Failure == "" {
			return nil, fmt.Errorf("read the flaky tests: entry %d leaves a field empty", index)
		}
	}
	return tests, nil
}
