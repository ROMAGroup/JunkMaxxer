#!/usr/bin/env bash
# Fails unless the build cache behind "$@" (a command that runs a shell script
# from standard input) already holds what the first `go vet` and the first
# `go test` of a package ask about the standard library.
set -euo pipefail
vetted="$("$@" <<'SH'
set -eu
cd "$(mktemp -d)"
printf 'module fixture\n\ngo 1.22\n' > go.mod
printf 'package fixture\n\nimport "net/http"\n\nfunc Get() string { return http.MethodGet }\n' > get.go
printf 'package fixture\n\nimport "testing"\n\nfunc TestGet(t *testing.T) {\n\tif Get() != "GET" {\n\t\tt.Fatal("wrong")\n\t}\n}\n' > get_test.go
# With -x, go names the vet.cfg of each package that it vets now, twice.
go vet -x . > vet.log 2>&1
go test -x -count=1 . > test.log 2>&1
echo "$(grep -c 'vet\.cfg' vet.log) $(grep -c 'vet\.cfg' test.log)"
SH
)"
read -r by_vet by_test <<<"$vetted"
echo "vet.cfg named: $by_vet times by go vet, $by_test by go test"
# Twice is the package itself. net/http brings in more than a hundred others.
for n in "$by_vet" "$by_test"; do
  # Written so that an answer that is no number fails too.
  if ! { [ "$n" -ge 1 ] && [ "$n" -le 8 ]; }; then
    echo "the image doesn't hold what a check needs" >&2
    exit 1
  fi
done
