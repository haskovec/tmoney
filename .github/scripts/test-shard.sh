#!/usr/bin/env bash
# Runs one shard of the test suite: test-shard.sh <shard>. The CI jobs run all
# of the shards at the same time (see .github/workflows/ci.yml).
#
# No test can get lost between the shards:
#   - A package that is too slow for one shard is split by test name. One part
#     runs the names that match a pattern (-run), and the other part runs all
#     the names that do not (-skip), with the same pattern.
#   - The shard "rest" runs each package that no other shard names, so a new
#     package needs no change here.
#
# To balance the shards again, move a package or change a pattern.
set -euo pipefail

# The first halves of the two slowest packages, by test name.
tui_first='^Test[A-H]'
investment_first='^Test[A-Q]'

# The whole packages of each shard.
tui_1=(internal/db)
tui_2=(internal/undo internal/transaction)
investment_1=(internal/app internal/reconciliation)
investment_2=()

# run_tests runs `go test` as `mise run test` does (see mise.toml).
run_tests() { go test -p 8 -timeout 30m "$@"; }

# run_shard runs part of a split package beside the whole packages of its
# shard, and fails if either one fails.
#   run_shard <package> <-run|-skip> <pattern> [whole package...]
run_shard() {
  local package=$1 mode=$2 pattern=$3 pid status=0
  shift 3
  run_tests "$mode" "$pattern" "./$package" &
  pid=$!
  if (($# > 0)); then
    run_tests "${@/#/./}" || status=1
  fi
  wait "$pid" || status=1
  return "$status"
}

case "${1:-}" in
tui-1) run_shard internal/tui -run "$tui_first" "${tui_1[@]}" ;;
tui-2) run_shard internal/tui -skip "$tui_first" "${tui_2[@]}" ;;
investment-1) run_shard internal/investment -run "$investment_first" "${investment_1[@]}" ;;
investment-2) run_shard internal/investment -skip "$investment_first" ${investment_2[@]+"${investment_2[@]}"} ;;
cli) run_tests ./internal/cli/... ;;
rest)
  module=$(go list -m)
  named=$(printf "$module/%s\n" internal/tui internal/investment \
    "${tui_1[@]}" "${tui_2[@]}" "${investment_1[@]}" ${investment_2[@]+"${investment_2[@]}"})
  named+=$'\n'$(go list ./internal/cli/...)
  all=$(go list ./...)
  # -x compares whole lines, so internal/tui does not take out internal/tui/dialog.
  mapfile -t rest < <(grep -vxF "$named" <<<"$all")
  run_tests "${rest[@]}"
  ;;
*)
  echo "usage: $0 tui-1|tui-2|investment-1|investment-2|cli|rest" >&2
  exit 2
  ;;
esac
