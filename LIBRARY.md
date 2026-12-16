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

## Generate a Rust byte library

Use `-library-bytes` with `-library -backend rust` to generate a safe Rust
module for a 64-bit target. The library API exposes the same mode through
`Options.Bytes`. Add `-check-sema` or set `Options.Check` to validate the
selection and lowering without writing files. No bindings are supported
in this mode.

Run the example in a fresh output directory with `goany` on PATH.
Set `TREEDB_REPO` to the absolute path of a TreeDB checkout containing
the pinned commit. Extract just the input files into this directory.

```sh
git -C "$TREEDB_REPO" archive b31ad87feee15486df440552b6cf60a43eb956c3 \
  go.mod go.sum internal/mvcckey/codec.go | tar -x
mkdir -p gen
goany -library -backend rust -library-bytes -output gen/keys \
  -source ./internal/mvcckey -exports EncodedLen,Append,VersionPrefix
rustc --edition=2021 --crate-type lib gen/keys.rs -o libkeys.rlib
```

An example client linked with `--extern keys=libkeys.rlib` can reuse its
destination even on an error. Each Go result has its own tuple position.

```rust
let dst = Some(Vec::with_capacity(128));
let (dst, err) = keys::Append(dst, Some(b"example"), 7);
assert_eq!(err, None);
let (prefix, ok) = keys::VersionPrefix(dst.as_deref());
assert!(ok && prefix.is_some());
let (dst, err) = keys::Append(dst, Some(b"example"), 0);
assert_eq!(err, Some(keys::GoError::ErrZeroTimestamp));
assert!(dst.is_some());
```

Go nil slices become `None`. Non-nil empty slices remain `Some`. A borrowed
input becomes `Option<&[u8]>` and a returned prefix cannot outlive the
input. A destination moves in and out as `Option<Vec<u8>>`. Use disjoint
storage for simultaneous input and output. An overlapping caller must
copy the input first. Error results use `Option<GoError>`, with a distinct
variant per sentinel, even when messages coincide. The MVCC variants are
`ErrKeyTooLarge`, `ErrMalformedKey`, `ErrWrongNamespace` and `ErrZeroTimestamp`.

Direct self-append updates the existing vector after evaluating the input.
An empty append preserves nil. Use `copy` as a standalone statement.
A nested copy can mutate a destination still borrowed by an earlier
operand. Split a computed ownership transfer and any computed field
that follows it into separate statements to preserve evaluation order.

Index loops preserve each iteration, including marker handling, bounds
checks and edits to the appended value.

The Rust emitter recognizes a byte range that appends the input byte
unchanged except for inserting one constant after a constant marker.
It checks the range variable, both writes, the shared destination and
the exact branch and continue structure. When the vector has room for
twice the input length, it initializes that spare region, writes a pair
at each step, advances by one or two positions and truncates the unused
tail. This trades extra stores for fewer unpredictable branches. It
never grows the vector on this path. Tighter capacities use the original
push and extend sequence. Empty input leaves a nil destination nil.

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

## Generate a Rust record library

Use `-library-records` with `-library -backend rust`, or set
`Options.Records`. Select a function by its Go name and a declared method
as `Record.Method`. A method selected through a type alias is emitted on
the original Rust record. Add `-check-sema` to validate the same selection
and lowering without writing an artifact. An invalid selection preserves
any previous output.

Run the following in a fresh directory. Set `TREEDB_REPO` to a TreeDB
checkout containing the pinned commit.

```sh
git -C "$TREEDB_REPO" archive b31ad87feee15486df440552b6cf60a43eb956c3 | tar -x
exports=IsValueLogFileID,ValueLogFileID,ValueLogSegmentID
exports=$exports,ValuePtrRecordLength,ValuePtrRecordLengthHintMatches
exports=$exports,ValuePtrIsCompressed,ValuePtrIsGrouped,ValuePtrSubIndex
exports=$exports,ValuePtrMarkCompressed,ValuePtrMarkGrouped
exports=$exports,PageChildRef,LeafLogChildRef,ChildRef.IsPage,ChildRef.IsLeafLog
exports=$exports,EncodeLogRecordRef,DecodeLogRecordRef,LogRecordRef.ValueLogFileID
exports=$exports,LogRecordRef.RecordLength,LogRecordRef.IsGrouped,LogRecordRef.ValuePtr
exports=$exports,LeafLogPtrFromValuePtr,ValuePtr.Encode,DecodeValuePtr
exports=$exports,EncodePackedValuePtr,DecodePackedValuePtr,PageHeader.Encode,DecodeHeader
goany -library -library-records -backend rust -source ./engine/page \
  -exports "$exports" -output gen/page
rustc --edition=2021 --crate-type lib -D warnings gen/page.rs -o libpage.rlib
```

The generated Rust API preserves record field names and declaration order.
Records implement `Clone`, `Copy`, `Debug`, `Default`, `PartialEq` and `Eq`.
Go named integer types and aliases become Rust type aliases. An unnamed
`(Record, error)` result becomes `Result<Record, String>` when every error
path returns a zero record and a supported `fmt.Errorf` message. Keep
the Go source loader's build configuration and Rust target at the same
word size when translating machine-sized integers or constants.

The supported operations include nested numeric records, read-only pointer
receivers, value receivers, direct calls with value arguments, fixed-width
integer conversions, wrapping addition, subtraction and multiplication,
constant shifts, bit masks, conditions, byte indexing and little-endian
loads and stores. Byte parameters are borrowed as `&[u8]` or `&mut [u8]`
according to their uses. A write needs a distinct, exclusive destination.
On the Go side, pass the equivalent visible slice with
`s[:len(s):len(s)]` when evaluating a reference call. The generated
code uses the Rust slice length as its bounds and accepts unaligned
buffers. A read-only Rust receiver reference corresponds to a non-nil Go
receiver.

A Go bounds failure becomes a `Trap::Bounds` panic payload. An explicit Go
`panic` with a supported string becomes `Trap::Panic(message)`.
Clients using Rust unwinding can classify these with `catch_unwind` and
`downcast_ref::<Trap>()`. The packed offset overflow stays distinct from a
short buffer and retains the order of the checks in Go.

The Go package must type-check before selection. For each reachable
function, the generator validates references and callees from the typed
Go AST. A selected path cannot access package state established by Go
initialization. It can fold constants and use the modeled standard
library operations. The module therefore has no Go package startup.
This API covers the selected calls and their buffer effects. Import-time
behavior and the behavior of other Go code in the process are outside
the source API.

The one admitted unsafe Go pattern is an endian-probed copy of unsigned
fields with an equivalent portable branch. The generator checks that the
probe reads an initialized local integer and that the package only uses
its private flag as a predicate. It validates the preceding byte bounds
check, the copy direction and extent, the Go field offsets and total size
across compiler targets, and the little-endian operation for each field.
It emits the portable operations after those checks. A change to the
layout or to either branch that breaks the proof fails generation.
Rust record layout is independent of the Go memory layout. Operations
such as mmap casts, pointer escape, pointer mutation, slice ownership
transfer and unmodeled external calls fail selection.

Run the focused compiler and Rust-client regression from the Goany root.

```sh
GOANY_NATIVE_REQUIRE_TOOLS=1 go test ./compiler/library -run TestRecord -count=1
```
