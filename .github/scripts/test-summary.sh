#!/usr/bin/env bash
# Writes the test counts, every Go package that failed with no failed test,
# every skipped test with the reason it gave, every flaky test, and the
# coverage totals from the reports task test leaves in reports/, or task
# test:race in reports/race/, as Markdown for a CI run's summary page. A skip is listed by
# name, so one that should not have happened is seen rather than counted as a
# pass, and so is a test that failed and then passed when it was run again,
# so it is fixed rather than forgotten.
set -euo pipefail

# The second argument is the section's title, and a third, "go", says the
# reports are the Go tests' alone, as task test:race writes them, so no
# frontend report is expected.
reports="${1:-reports}"
title="${2:-Tests on ${RUNNER_OS:-$(uname -s)}}"
only="${3:-}"
module="github.com/inkuna-ai/inkuna"

echo "### $title"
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
    # A package that failed with no failed test, such as one whose test
    # binary was killed before a test started, leaves gotestsum no test to
    # run again, so it reruns the package with none selected and that run
    # passes. Such a package is named with the line of its output that says
    # why, by the rule cmd/testcheck fails task test on. A package runs again
    # only after its last run ended, so a run is its events since then.
    | (reduce (.[] | select((.Package // "") != "")) as $e ({runs: {}, failed: {}};
        $e.Package as $p
        | if ($e.Test // "") != "" then
            if $e.Action == "fail" then .runs[$p].testFailed = true else . end
          elif $e.Action == "output" then
            ($e.Output | rtrimstr("\n") | rtrimstr("\r")) as $line
            | if $e.OutputType == "frame" or ($line | test("^\\s*$")) then .
              elif ($line | startswith("*** Test killed")) then .runs[$p].killed = $line
              elif .runs[$p].first == null then .runs[$p].first = $line
              else . end
          elif $e.Action == "fail" then
            (if .failed[$p] == null and (.runs[$p].testFailed | not) then
              .failed[$p] = (if ($e.FailedBuild // "") != "" then "the build of \($e.FailedBuild) failed"
                else .runs[$p].killed // .runs[$p].first // "it printed nothing" end)
            else . end)
            | del(.runs[$p])
          elif $e.Action == "pass" or $e.Action == "skip" or $e.Action == "start" then del(.runs[$p])
          else . end)
        | .failed | to_entries | map({Package: .key, Reason: .value})) as $broken
    | "**Go:** \($done | map(select(.Action == "pass")) | length) passed, \($skips | length) skipped, \($done | map(select(.Action == "fail")) | length) failed, \($flaky | length) flaky\(if ($broken | length) > 0 then ", \($broken | length) packages failed with no failed test" else "" end).",
      "",
      if ($broken | length) > 0 then
        "| Go package that failed with no failed test, which task test fails on | Why |",
        "| --- | --- |",
        ($broken | sort_by(.Package)[] | "| `\(.Package | pkg)` | `\(.Reason | gsub("`"; "") | gsub("\\|"; "\\|"))` |"),
        ""
      else empty end,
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
elif [ "$only" != "go" ]; then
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
