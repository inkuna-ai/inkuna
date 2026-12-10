#!/usr/bin/env bash
# Writes the test counts, every skipped test with the reason it gave, every
# flaky test, and the coverage totals from the reports task test leaves in
# reports/, as Markdown for a CI run's summary page. A skip is listed by
# name, so one that should not have happened is seen rather than counted as a
# pass, and so is a test that failed and then passed when it was run again,
# so it is fixed rather than forgotten.
set -euo pipefail

reports="${1:-reports}"
module="github.com/inkuna-ai/inkuna"

echo "### Tests on ${RUNNER_OS:-$(uname -s)}"
echo

if [ -f "$reports/go-test.json" ]; then
  jq -rs --arg module "$module" '
    def pkg: if . == $module then "." else ltrimstr($module + "/") end;
    # The reason a test gave is the output line its t.Skip printed, which
    # names the test file and line.
    (map(select(.Action == "output" and .Test != null))
      | group_by([.Package, .Test])
      | map({key: "\(.[0].Package) \(.[0].Test)",
             value: ([.[].Output | select(test("^ +[^ ]+_test\\.go:[0-9]+: ")) | sub("^ +"; "") | rtrimstr("\n")] | join(" "))})
      | from_entries) as $reasons
    # A test that failed is run again, so each test counts by how it ended
    # last, and one that failed before it passed is flaky.
    | (map(select(.Test != null and (.Action == "pass" or .Action == "fail" or .Action == "skip")))
        | group_by([.Package, .Test])
        | map({Package: .[0].Package, Test: .[0].Test, Action: .[-1].Action, failed: any(.[]; .Action == "fail")})) as $done
    | ($done | map(select(.Action == "skip"))) as $skips
    | ($done | map(select(.Action == "pass" and .failed and (.Test | contains("/") | not)))) as $flaky
    | "**Go:** \($done | map(select(.Action == "pass")) | length) passed, \($skips | length) skipped, \($done | map(select(.Action == "fail")) | length) failed, \($flaky | length) flaky.",
      "",
      if ($flaky | length) > 0 then
        "| Flaky Go test: failed, then passed when run again | Package |",
        "| --- | --- |",
        ($flaky | sort_by(.Package, .Test)[] | "| `\(.Test)` | `\(.Package | pkg)` |"),
        ""
      else empty end,
      if ($skips | length) > 0 then
        "| Skipped Go test | Package | Reason |",
        "| --- | --- | --- |",
        ($skips | sort_by(.Package, .Test)[] | "| `\(.Test)` | `\(.Package | pkg)` | \(($reasons["\(.Package) \(.Test)"] // "") | gsub("\\|"; "\\|")) |"),
        ""
      else empty end
  ' "$reports/go-test.json"
else
  echo "**Go:** no report; the Go tests did not run."
  echo
fi

if [ -f "$reports/frontend-junit.xml" ]; then
  tests="$(grep -o '<testsuites [^>]*' "$reports/frontend-junit.xml" | grep -o ' tests="[0-9]*"' | grep -o '[0-9]*' || echo 0)"
  failures="$(grep -o '<testsuites [^>]*' "$reports/frontend-junit.xml" | grep -o ' failures="[0-9]*"' | grep -o '[0-9]*' || echo 0)"
  skipped="$(grep -c '<skipped' "$reports/frontend-junit.xml" || true)"
  echo "**Frontend:** $((tests - failures - skipped)) passed, ${skipped} skipped, ${failures} failed."
  echo
  if [ "$skipped" -gt 0 ]; then
    echo "Skipped frontend tests are named in \`frontend-junit.xml\` in the run's reports."
    echo
  fi
else
  echo "**Frontend:** no report; the frontend tests did not run."
  echo
fi

if [ -f "$reports/go-coverage.out" ]; then
  echo "**Go coverage:** $(go tool cover -func="$reports/go-coverage.out" | awk '/^total:/ {print $NF}') of statements."
  echo
fi
if [ -f "$reports/frontend-coverage/coverage-summary.json" ]; then
  echo "**Frontend coverage:** $(jq -r '.total.statements.pct' "$reports/frontend-coverage/coverage-summary.json")% of statements."
  echo
fi
