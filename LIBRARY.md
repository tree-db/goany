# Export Go functions for C++ and Rust

From a Go module with a self-contained package in ./page, select one or more
exported functions by name. No Go main or Go runtime is required by the client.

```sh
goany -library -source ./page -exports Mark,Strip -backend cpp -output gen/page
goany -library -source ./page -exports Mark,Strip -backend rust -output gen/page
rustc --edition=2021 --crate-type lib gen/page.rs -o libpage.rlib
```

Structs retain exported Go names. Private struct names receive the prefix
`goany_type_` to keep them distinct from generated locals and Rust scalars.

Include gen/page.hpp from C++17 and call goany::Mark. Link a Rust client with
`--extern page=libpage.rlib` and call page::Mark. The C++ header uses inline
functions. Use one generated selection per namespace. These are source APIs.
No shared memory layout or stable cross-language binary ABI is assumed.

The loader type-checks the build-selected package with read-only modules.
It follows direct calls from the selected functions, folds constants and
includes referenced structs. Unselected bodies still need to type-check.
Add -check-sema to validate without writing a file. Invalid selections leave
any existing artifact intact, so callers must check exit status.

The subset covers bool, uint8/16/32/64 and flat named structs of exported
scalar fields, single unnamed returns, field reads, local short declarations,
simple assignments, if/else blocks, unsigned wrapping arithmetic, comparisons,
bit masks and shifts by untyped constants. Arguments are copied. Imports,
package init effects, mutable globals in the selection, dynamic calls, methods,
slices, pointers, loops and many other Go constructs are rejected. Normal
program generation stays on its existing runtime and backends.

## Supply a native helper

Pass -bindings bindings.json with an explicit array of replacements.

```json
[{"go":"mask","native":"external_mask","params":["uint32"],"result":"uint32"}]
```

The selected caller must reach the package function mask with that exact
scalar signature. Write Go `byte` as `uint8` in the manifest. A binding stops traversal of that helper. Duplicate,
unused, unknown and mismatched entries fail. No source snippets are accepted.
Implement the declared global external_mask in a separate C++ translation
unit. For Rust, load the generated file as a module in a wrapper crate, define
external_mask at crate root and re-export the public module functions. The
caller owns native linkage, purity and equivalence with Go. Use unique symbols
that do not conflict with the wrapper or standard library.

Native names must be distinct from selected exports. Avoid C++ integer
macros such as `UINT32_MAX` and `INT64_C` in all names retained by the header.

With g++ and rustc installed, build the formatter and test both clients
from the compiler repository root.

```sh
make -C compiler/astyle -f Makefile.cgo
GOANY_NATIVE_REQUIRE_TOOLS=1 go test ./cmd -run TestLibrary -count=1
```

## Check a Rust byte selection

Use `-library-bytes` with `-library -backend rust -check-sema`. This option
checks the selected functions and their direct callees. It requires no output
stem. The library API exposes the equivalent `Options.Bytes` and
`Options.Check` settings.

```sh
goany -library -backend rust -library-bytes -check-sema \
  -source ./internal/mvcckey \
  -exports EncodedLen,Append,VersionPrefix
```

The byte subset uses 64-bit Go `int`, bool, fixed-width unsigned integers
and byte slices, with up to four results. It supports local byte arrays,
direct calls, conditionals, integer switches, byte ranges and index loops.
Byte ranges need a short declaration over a borrowed slice, as in
`for i := range s` or `for _, b := range s`. A call that takes ownership
of a destination cannot appear alongside a read of that destination
in the same assignment or return. Panic messages must be UTF-8.
Integer operations use Go wrapping and comparison semantics. Runtime
division, remainder and shifts are outside the subset. The checker rejects
unsupported syntax, types, operations and call or result shapes.

Slice inputs are borrowed unless the checker proves that a single input
is an exclusive destination returned to its caller. A borrowed prefix has
the lifetime of one input, whose accessible bytes are those in the input
length. For Go reference calls, clip borrowed inputs to `cap(s) == len(s)`
with `s[:len(s):len(s)]` so reslicing cannot reveal bytes beyond the
Rust view. Leave reusable destinations at their actual capacity.
A Go slice may have spare capacity after taking a prefix. The
checker propagates bounds requirements across direct calls and rejects
reads that could expose that spare capacity. It accepts calls from owned
buffers into helpers that read only within the current length. The
destination represents a reusable buffer whose initial capacity can be
inspected. Capacity after append is unspecified and the checker rejects
observing it, including through a direct helper call. Borrowed parameters
retain their borrowed representation throughout the function. Use a local
for a fresh allocation instead of assigning it to a borrowed parameter.
Borrowed inputs must be independent of the destination, and the checker
rejects overlap inside the selection. Fresh slices may be
returned and passed to other selected functions as their own storage.
The checker allows temporary views of local arrays for checked operations
and checks owned reslice bounds before they can expose spare capacity.
The plan retains the distinction between nil and non-nil empty slices.

The supported standard operations include `bytes.Equal`, `bytes.HasPrefix`
and the `Uint64` and `PutUint64` methods of `binary.BigEndian`. A package
byte array must be private, initialized with constants and used only as
read-only data throughout the package. Ranges cannot retain views of
mutable local arrays. Each sentinel is a distinct binding initialized by
`errors.New` with a constant message. The checker rejects reassignment and
address-taking inside the package. Go callers must leave exported sentinel
bindings unchanged to preserve their declared identities. The checker
rejects unknown package initialization effects, mutable globals and
dynamic calls. Native bindings remain available in ordinary library mode.

To replay the full MVCC selection, extract the package and module metadata
from TreeDB commit `b31ad87feee15486df440552b6cf60a43eb956c3`. Run these
commands from the Goany checkout with the path to the TreeDB checkout set
in `TREEDB_REPO`.

```sh
(
set -eu
codec_dir=$(mktemp -d)
trap 'rm -r "$codec_dir"' EXIT
git -C "$TREEDB_REPO" archive b31ad87feee15486df440552b6cf60a43eb956c3 \
  go.mod go.sum internal/mvcckey/codec.go | tar -x -C "$codec_dir"
GOANY_BYTE_CODEC_DIR="$codec_dir/internal/mvcckey" go test ./compiler/library \
  -run TestByteCheck -bench BenchmarkByteCheck -benchmem
)
```

The benchmark measures typed package loading and the additional byte
selection pass separately on the same source.
