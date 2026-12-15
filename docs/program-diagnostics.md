# Boundaries of program translation

Program mode needs a Go body for each function it visits. Assembly declarations
without a body now stop translation at the declaration with a source location.
Select a pure package or supply a Go implementation before translating again.

Pointer lowering maintains package-local allocation pools. A function imported
from another user package that returns a pointer can require a hidden pool
argument and additional return values. A normal program call cannot reproduce
that contract. Goany rejects such direct calls at the call site before writing
backend output. This check covers imported pointer results, including tuple
results. It does not model arbitrary dynamic calls, aliasing or ownership.
Standard library functions and Goany runtime modules use separate adapters.

Run `go test ./cmd -run TestNativeUnsupportedBodies` after building AStyle to
exercise both failure modes.

## Evaluation order in indexed compound assignments

Avoid relying on a particular compiler's choice of when to read a variable
that another operand changes. In `a[idx()+i] &^= reset()`, the call to
`idx` precedes `reset`. If `reset` also changes `i`, the
[Go specification](https://go.dev/ref/spec#Order_of_evaluation) allows
different values for that read. The C++, Rust and JavaScript backends
capture this mixed index before the RHS. The Go 1.26 compiler can read
`i` later. Use separate statements for the calls and the index calculation
when a specific result is required.
