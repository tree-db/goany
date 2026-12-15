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
