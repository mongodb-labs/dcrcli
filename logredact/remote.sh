# Run by bash on the source host. Variables above this script are shell-quoted
# data supplied on stdin. Stdout is reserved for sanitized records and frames.
set -eu
export LC_ALL=C
command -v jq >/dev/null || exit 127
[[ $path == /* && $path != */ ]] || exit 1
dir=${path%/*}/
[[ -r $dir && -x $dir ]] || exit 1
# BSD stat without a pathname uses fstat on stdin.
opened_stat() {
    stat -Lc '%d:%i:%s' /dev/fd/3 2>/dev/null || stat -f '%d:%i:%z' <&3
}
decode() {
    if [[ $file == *.gz ]]; then gzip -dc; else cat; fi
}
printf '%s\n' "$protocol"
for file in "$path" "$path".*; do
    suffix=${file#"$path"}
    [[ $suffix =~ $rotation && ! -L $file && -f $file ]] || continue
    echo file
    if ! exec 3< "$file"; then echo discard; continue; fi
    # Check the opened file against the directory entry before reading.
    snapshot=$(opened_stat) || snapshot=
    identity=$(stat -c '%d:%i' "$file" 2>/dev/null || stat -f '%d:%i' "$file") || identity=
    size=${snapshot##*:}
    if [[ -L $file || ! -f /dev/fd/3 || ${snapshot%:*} != "$identity" || ! $size =~ ^[0-9]+$ ]]; then
        exec 3<&-
        echo discard
        continue
    fi
    # Keep one byte beyond the limit so jq can count oversized records.
    # Inspect each process separately: a corrupt gzip invalidates this file;
    # a failed redactor invalidates the run.
    set +e
    head -c "$size" <&3 | decode | cut -b "1-$((limit+1))" | jq -RrcM --argjson policy "$policy" --argjson limit "$limit" "$filter"
    status=("${PIPESTATUS[@]}")
    set -e
    final=$(opened_stat) || final=
    exec 3<&-
    (( status[3] == 0 && status[2] == 0 )) || exit 2
    if [[ -z $final ]] || (( ${final##*:} < size || status[0] != 0 || status[1] != 0 )); then
        echo discard
    else
        echo 'end 0'
    fi
done
echo done
