#!/usr/bin/env bash
# Fail on a common misspelling or a word that isn't spelled the US way, in any text file of
# the repository: code, comments, docs, skills, scripts, configuration, and file names. New
# files count too, unless they are ignored.
#
# misspell knows whole words. The patterns find what it doesn't: a word that is a part of an
# identifier (honorX, isCanceled), and some that its list lacks. They start with a capital or
# a small letter and go on in small ones, so that finalIsEmpty isn't taken for one.
set -euo pipefail

cd "$(dirname "${BASH_SOURCE[0]}")/.."

# License texts, what is generated, data of gorm, checksums, and this file.
skip='(^|/)LICENSE$|\.pb\.go$|codegen\.proto$|testdata/gorm_naming\.json$|\.sum$|^dev/spell-check\.sh$'
files=()
while IFS= read -r f; do
    if [ -f "$f" ]; then files+=("$f"); fi
done < <(git ls-files -co --exclude-standard | grep -vE "$skip")

our='([Bb]ehavi|[Hh]on|[Nn]eighb|[Ff]av|[Ff]lav|[Cc]ol|[Ll]ab|[Hh]arb|[Ee]ndeav|[Rr]um|[Hh]um|[Rr]ig|[Vv]ap)our([^a-z]|$|s|ed|ing|able|ite|hood|al|ly)'
double='([Cc]ancel|[Ll]abel|[Mm]odel|[Tt]ravel|[Ss]ignal|[Mm]arshal|[Cc]hannel|[Tt]unnel|[Ff]uel|[Ll]evel|[Pp]anel)l(ed|ing|er|ers|able)([^a-z]|$)'
verbs='[Rr]ecogn|[Ss]erial|[Nn]ormal|[Ii]nitial|[Cc]anonical|[Tt]oken|[Ss]ynchron|[Aa]uthor|[Oo]ptim|[Pp]arenthes|[Cc]ategor|[Cc]ustom|[Ee]mphas|[Gg]eneral|[Ll]ocal|[Mm]aterial|[Mm]emor|[Mm]inim|[Mm]axim|[Oo]rgan|[Pp]riorit|[Rr]eal|[Ss]pecial|[Ss]tandard|[Ss]ummar|[Uu]til|[Vv]isual|[Cc]apital|[Ff]inal|[Aa]nonym|[Cc]entral|[Rr]andom|[Ss]anit|[Ss]tabil|[Ee]qual|[Ff]ormal|[Mm]odern|[Nn]eutral|[Pp]arameter|[Pp]lural|[Ss]ingular|[Vv]irtual|[Pp]enal|[Hh]armon|[Mm]onet|[Ss]ymbol|[Cc]rystall'
ise="($verbs)is(e|es|ed|er|ers|ing|ation|ations|able)([^a-z]|\$)"
words='([Aa]naly|[Cc]ataly|[Pp]araly)s(e|ed|er|ers|ing)([^a-z]|$)|[Cc]atalogue|[Pp]rogrammes?([^a-z]|$)|[Gg]rey([^a-z]|$)|[Ll]icence|[Aa]rtefact|[Jj]udgement|[Aa]cknowledgement|[Ff]ulfil(s|ment)?([^a-z]|$)|[Ee]nrol(s|ment)?([^a-z]|$)|[Ww]hilst|[Aa]mongst|[Ll]earnt|[Ss]pelt|[Aa]fterwards|(^|[^a-z])[Tt]owards|[Dd]efence|[Oo]ffence|[Pp]retence|([^a-z]|^)([Rr]e)?[Cc]entre[sd]?([^a-z]|$)|[Ss]ceptic|([^a-z]|^)[Cc]heques?([^a-z]|$)'

fail=0
if ! printf '%s\0' "${files[@]}" | xargs -0 go run github.com/golangci/misspell/cmd/misspell@v0.8.0 -locale US -error; then fail=1; fi
if printf '%s\0' "${files[@]}" | xargs -0 grep -nIHE "$our|$double|$ise|$words"; then fail=1; fi
if printf '%s\n' "${files[@]}" | grep -E "$our|$double|$ise|$words"; then fail=1; fi
if [ "$fail" -ne 0 ]; then
    echo "spell-check: use the US spelling (see above)"
    exit 1
fi
echo "spelling ok"
