package library

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const recordFixture = `
import (
    bin "encoding/binary"
    "fmt"
    "unsafe"
)

type Count uint32
type Offset uint64
type Ref struct { Offset Offset }
type Alias = Ref
type Child struct { Nested Ref; Count Count }
type Wire struct { Wide uint64; Lo uint32; Hi uint32 }
const wireSize = 16

// The selected functions are independent of this package startup state.
var cache [4]uint32
func init() { cache[1] = 9 }

var little = func() bool {
    var v uint16 = 1
    return *(*byte)(unsafe.Pointer(&v)) == 1
}()

func (w *Wire) Write(buf []byte) {
    _ = buf[wireSize-1]
    if little {
        *(*[wireSize]byte)(unsafe.Pointer(&buf[0])) = *(*[wireSize]byte)(unsafe.Pointer(w))
        return
    }
    bin.LittleEndian.PutUint64(buf[0:8], w.Wide)
    bin.LittleEndian.PutUint32(buf[8:12], w.Lo)
    bin.LittleEndian.PutUint32(buf[12:16], w.Hi)
}
func Read(buf []byte) Wire {
    _ = buf[wireSize-1]
    if little {
        var w Wire
        *(*[wireSize]byte)(unsafe.Pointer(&w)) = *(*[wireSize]byte)(unsafe.Pointer(&buf[0]))
        return w
    }
    return Wire{
        Wide: bin.LittleEndian.Uint64(buf[0:8]),
        Lo: bin.LittleEndian.Uint32(buf[8:12]),
        Hi: bin.LittleEndian.Uint32(buf[12:16]),
    }
}
func (r Ref) Number() Offset { return r.Offset }
func (c *Child) Number() Offset { return c.Nested.Number() }
func Pack(buf []byte, r Alias) {
    _ = buf[3]
    if r.Offset > Offset(^uint32(0)) {
        panic("packed offset overflow")
    }
    bin.LittleEndian.PutUint32(buf[0:4], uint32(r.Offset))
}
func Unpack(buf []byte) Alias {
    return Alias{Offset: Offset(bin.LittleEndian.Uint32(buf[0:4]))}
}
func Try(v Count) (Alias, error) {
    if v == 0 {
        return Alias{}, fmt.Errorf("invalid count %d", v)
    }
    return Alias{Offset: Offset(v)}, nil
}
func Byte(buf []byte, index int64, v byte) { buf[index] = v }
func trip() int { panic("evaluate high") }
func ReadRange(buf []byte, low int) uint32 {
    return bin.LittleEndian.Uint32(buf[low:trip()])
}
func SignedRight(v int32) int32 { return v >> 32 }
func UnsignedRight(v uint8) uint8 { return v >> 8 }
func Wrap(v Count) Count {
    v |= 0xf
    v &^= 0x8
    return v+1
}
`

func TestRecordRustClient(t *testing.T) {
	dir := byteSource(t, recordFixture)
	opt := Options{
		Dir: dir, Backend: "rust", Records: true,
		Output:  filepath.Join(dir, "records"),
		Exports: "Read,Wire.Write,Alias.Number,Child.Number,Pack,Unpack,Try,Byte,ReadRange,SignedRight,UnsignedRight,Wrap",
	}
	if err := Generate(opt); err != nil {
		t.Fatal(err)
	}
	src, err := os.ReadFile(opt.Output + ".rs")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(src), "unsafe") {
		t.Fatal("record selection published unsafe Rust")
	}
	opt.Exports = "Wrap,UnsignedRight,SignedRight,ReadRange,Byte,Try,Unpack,Pack,Child.Number,Alias.Number,Wire.Write,Read"
	if err := Generate(opt); err != nil {
		t.Fatal(err)
	}
	reordered, err := os.ReadFile(opt.Output + ".rs")
	if err != nil || string(reordered) != string(src) {
		t.Fatalf("record output changed with export ordering: %v", err)
	}
	rustc, err := exec.LookPath("rustc")
	if err != nil {
		if os.Getenv("GOANY_NATIVE_REQUIRE_TOOLS") == "1" {
			t.Fatalf("rustc: %v", err)
		}
		t.Skip("rustc unavailable")
	}
	client := filepath.Join(dir, "client.rs")
	if err := os.WriteFile(client, []byte(`
mod records;
use records::*;
use std::panic::{catch_unwind, AssertUnwindSafe};

fn trap(f: impl FnOnce()) -> Trap {
    *catch_unwind(AssertUnwindSafe(f)).unwrap_err().downcast::<Trap>().unwrap()
}

fn main() {
    let mut b = [0x88; 19];
    let w = Wire { Wide: 0x0807060504030201, Lo: 0x0c0b0a09, Hi: 0x100f0e0d };
    w.Write(&mut b[1..]);
    assert_eq!(&b[1..17], &[1,2,3,4,5,6,7,8,9,10,11,12,13,14,15,16]);
    assert_eq!((b[0], b[17]), (0x88, 0x88));
    assert_eq!(Read(&b[1..]), w);
    let a: Alias = Ref { Offset: 0x04030201 };
    let c = Child { Nested: a, Count: 9 };
    assert_eq!(c.Number(), a.Number());
    Pack(&mut b[1..5], a);
    assert_eq!(Unpack(&b[1..5]), a);
    assert_eq!(Try(2), Ok(Ref { Offset: 2 }));
    assert_eq!(Try(0), Err("invalid count 0".to_owned()));
    let before = b;
    let overflow = Alias { Offset: 1 << 32 };
    assert_eq!(trap(|| Pack(&mut b[1..5], overflow)), Trap::Panic("packed offset overflow"));
    assert_eq!(trap(|| Pack(&mut b[1..4], overflow)), Trap::Bounds);
    assert_eq!(trap(|| w.Write(&mut b[1..16])), Trap::Bounds);
    assert_eq!(trap(|| { Read(&b[1..16]); }), Trap::Bounds);
    assert_eq!(trap(|| Byte(&mut b[1..5], -1, 0)), Trap::Bounds);
    assert_eq!(b, before);
    Byte(&mut b[1..5], 0, 0xff);
    assert_eq!(b[1], 0xff);
    assert_eq!(trap(|| { ReadRange(&b, -1); }), Trap::Panic("evaluate high"));
    assert_eq!(SignedRight(-5), -1);
    assert_eq!(SignedRight(5), 0);
    assert_eq!(UnsignedRight(128), 0);
    assert_eq!(Wrap(u32::MAX), 0xfffffff8);
}
`), 0600); err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(dir, "client.exe")
	if out, err := exec.Command(rustc, "--edition=2021", "-D", "warnings", "-o", exe, client).CombinedOutput(); err != nil {
		t.Fatalf("Rust compile: %v\n%s", err, out)
	}
	if out, err := exec.Command(exe).CombinedOutput(); err != nil {
		t.Fatalf("Rust record client: %v\n%s", err, out)
	}
}

func TestRecordRejectionPreservesOutput(t *testing.T) {
	cases := []struct {
		name, source, roots, diagnostic string
	}{
		{"offset mismatch", strings.Replace(recordFixture, "w.Lo)", "w.Hi)", 1), "Wire.Write", "equivalent size, offsets"},
		{"guard mutation", recordFixture + "\nfunc init() { little = false }\n", "Wire.Write", "verified endian probe"},
		{"unproven guard", strings.Replace(recordFixture, "unsafe.Pointer(&v)) == 1", "unsafe.Pointer(&v)) == 0", 1), "Read", "verified endian probe"},
		{"selected init state", recordFixture + "\nfunc ReadCache() uint32 { return fromCache() }\nfunc fromCache() uint32 { return cache[1] }\n", "ReadCache", "direct buffer parameter"},
		{"receiver write", recordFixture + "\nfunc (p *Ref) Clear() { p.Offset = 0 }\n", "Ref.Clear", "record writes"},
		{"pointer escape", recordFixture + "\nfunc (p *Ref) Pointer() *Ref { return p }\n", "Ref.Pointer", "unsupported record value type"},
		{"wrong buffer kind", recordFixture + "\nfunc Other(buf []uint32) uint32 { return buf[0] }\n", "Other", "unsupported record value type"},
		{"duplicate method alias", recordFixture, "Alias.Number,Ref.Number", "invalid or duplicate record export"},
		{"missing export", recordFixture, "Child.Missing", "invalid or duplicate record export"},
		{"tuple return", recordFixture + "\nfunc Forward(v Count) (Alias, error) { return Try(v) }\n", "Forward", "one expression per result"},
		{"custom formatter", recordFixture + "\nfunc (v Count) Format(s fmt.State, verb rune) {}\n", "Try", "custom formatting methods"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := byteSource(t, c.source)
			opt := Options{Dir: dir, Backend: "rust", Records: true, Output: filepath.Join(dir, "records"), Exports: c.roots}
			if err := os.WriteFile(opt.Output+".rs", []byte("previous Rust"), 0600); err != nil {
				t.Fatal(err)
			}
			for _, check := range []bool{true, false} {
				opt.Check = check
				err := Generate(opt)
				if err == nil || !strings.Contains(err.Error(), c.diagnostic) {
					t.Fatalf("want %q, got %v", c.diagnostic, err)
				}
				if out, err := os.ReadFile(opt.Output + ".rs"); err != nil || string(out) != "previous Rust" {
					t.Fatalf("rejection changed artifact: %q %v", out, err)
				}
			}
		})
	}
}
