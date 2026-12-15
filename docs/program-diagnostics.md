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
