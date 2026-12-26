#!/usr/bin/env bash
# Fail when what a program compiles for one more model has grown. Every method of a generic
# type is compiled again for each type argument, called or not, so work done in a method of
# orm.Repo[T], and not in the type-free core it calls, costs each program as many times as it
# has models. The size of the machine code doesn't depend on the load or the speed of the
# host, as the time does. The limits are half again the size on arm64 and amd64.
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$root"

# In the root module, so that it builds against this tree; go's ./... skips a leading dot.
dir="$(mktemp -d dev/.generic-size.XXXXXX)"
trap 'rm -rf "$dir"' EXIT

# size prints the bytes and the functions compiled for a package that evaluates the arguments.
size() {
    local e out
    {
        echo 'package size'
        echo 'import ("liteorm.org/orm"; "liteorm.org/query")'
        echo 'type A struct { ID int64; Bs []B; Cs []C }'
        echo 'type B struct { ID, AID int64; Name string }'
        echo 'type C struct { ID, AID int64; Note string }'
        echo 'type S string'
        echo 'func use(...any) {}'
        echo 'func Use() {'
        for e in "$@"; do echo "    use($e)"; done
        echo '}'
    } >"$dir/size.go"
    out="$(go build -gcflags=-S "./$dir" 2>&1)" || { echo "$out" >&2; return 1; }
    awk '/ STEXT / { sub(/.* size=/, ""); bytes += $1; n++ } END { print bytes+0, n+0 }' <<<"$out"
}

first=('orm.NewRepo[A](nil)' 'query.NewRepo[A](nil)' 'query.Update[A](nil)' 'query.Delete[A](nil)'
    'query.Col[string]("x")' 'query.Col[A]("x")' 'orm.Assoc[A, B](nil, "Bs", nil)')
measured="$(size "${first[@]}")"
read -r bytes functions <<<"$measured"
fail=0

# check adds one instantiation to the first ones and compares what it adds with its limits.
check() {
    local b f measured
    measured="$(size "${first[@]}" "$1")"
    read -r b f <<<"$measured"
    b=$((b - bytes)) f=$((f - functions))
    if [ "$b" -le 0 ]; then
        echo "$1 compiles to nothing: the measurement is broken"; fail=1
    elif [ "$b" -gt "$2" ] || [ "$f" -gt "$3" ]; then
        echo "$1 compiles to $b bytes in $f functions, more than $2 in $3: move work out of the generic methods"; fail=1
    elif [ "${VERBOSE:-}" ]; then
        echo "$1: $b bytes, $f functions (limits $2, $3)"
    fi
}
check 'orm.NewRepo[B](nil)' 30500 240
check 'query.NewRepo[B](nil)' 19500 150
check 'query.Update[B](nil)' 4600 28
check 'query.Delete[B](nil)' 2500 17
check 'query.Col[S]("x")' 49000 105
check 'orm.Assoc[A, C](nil, "Cs", nil)' 3700 27
[ "$fail" -eq 0 ] && echo "generic size ok"
