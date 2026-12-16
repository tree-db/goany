package library

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func byteSource(t testing.TB, source string) string {
	t.Helper()
	dir := t.TempDir()
	for name, text := range map[string]string{
		"go.mod":   "module example.org/bytecheck\n\ngo 1.24\n",
		"codec.go": "package codec\n" + source,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

const byteFixture = `
import (
 b "bytes"
 "encoding/binary"
 "errors"
 "math"
)

var bad = errors.New("zero timestamp")
var marker = [...]byte{0, 'K'}
const limit = math.MaxUint16

func Count(key []byte) int {
 n := 0
 for _, b := range key {
  if b != 0 { n++ }
 }
 return n
}

func Prefix(key []byte) (prefix []byte, ok bool) {
 if !b.HasPrefix(key, marker[:]) { return nil, false }
 return key[:2], true
}

func Append(out, key []byte, version uint64) ([]byte, error) {
 if version == 0 || len(key) > limit { return out, bad }
 var versionBytes [8]byte
 binary.BigEndian.PutUint64(versionBytes[:], ^version)
 out = reserve(out, len(key)+10)
 out = append(out, marker[:]...)
 out = append(out, key...)
 return append(out, versionBytes[:]...), nil
}

func reserve(out []byte, extra int) []byte {
 if cap(out)-len(out) >= extra { return out }
 dst := make([]byte, len(out), len(out)+extra)
 copy(dst, out)
 return dst
}

func Fresh(key []byte) ([]byte, error) {
 var out []byte
 var err error
 out, err = Append(out, key, 1)
 return out, err
}
`

func TestByteCheckContracts(t *testing.T) {
	const roots = "Count,Append,Prefix,Fresh"
	dir := byteSource(t, byteFixture)
	plan, err := checkByteLibrary(dir, roots)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]struct {
		dst int
		out byteResult
	}{
		"Prefix": {dst: -1, out: byteResult{Index: 0, From: 0, RetainsSpare: true}},
		"Append": {dst: 0, out: byteResult{Index: 0, From: 0, Owned: true, AfterAppend: true, RetainsSpare: true}},
		"Fresh":  {dst: -1, out: byteResult{Index: 0, From: -1, Owned: true, AfterAppend: true, RetainsSpare: true}},
		"Count":  {dst: -1, out: byteResult{Index: -1, From: -1}},
	}
	if len(plan.Order) != len(want)+1 {
		t.Fatalf("expected one reachable helper, got %d bodies", len(plan.Order))
	}
	for _, f := range plan.Order {
		if f.Destination == -2 {
			t.Fatalf("unresolved contract for %s", f.Object.Name())
		}
		if w, ok := want[f.Object.Name()]; ok && (w.dst != f.Destination || w.out != f.Result || !f.Export) {
			t.Fatalf("%s destination/result = %d/%+v", f.Object.Name(), f.Destination, f.Result)
		}
	}
	// A changed marker, renamed bindings and a different loop body exercise
	// typed operations without relying on the original fixture structure.
	edited := strings.NewReplacer("reserve", "extend", "versionBytes", "trailer",
		"'K'", "'R'", "if b != 0 { n++ }", "if b == 3 { n += 2 }").Replace(byteFixture)
	if _, err := checkByteLibrary(byteSource(t, edited), roots); err != nil {
		t.Fatal(err)
	}
	if err := Generate(Options{Dir: dir, Exports: roots, Backend: "rust", Check: true, Bytes: true}); err != nil {
		t.Fatal(err)
	}
}

func TestByteCheckOwnedParameterCanReallocate(t *testing.T) {
	dir := byteSource(t, `func F(dst []byte) []byte {
 if len(dst)==0 { dst=make([]byte,1,cap(dst)+1) }
 return dst
}`)
	plan, err := checkByteLibrary(dir, "F")
	if err != nil {
		t.Fatal(err)
	}
	f := plan.Order[0]
	if f.Destination != 0 || !f.Result.Owned || !f.Capacity[0] {
		t.Fatalf("destination %d, result %+v, capacity %v", f.Destination, f.Result, f.Capacity)
	}
}

func TestByteCheckRejects(t *testing.T) {
	cases := []struct{ name, source, diagnostic string }{
		{"local array escapes", `func F() []byte { var a [8]byte; return a[:] }`, "cannot escape"},
		{"local array alias", `func F() int { var a [8]byte; b:=a[:]; return len(b) }`, "array view cannot be stored"},
		{"unknown init", `import "fmt"; func F() int { return len(fmt.Sprint(4)) }`, "unknown package initialization"},
		{"init routine", `func init() {};func F() int { return 1 }`, "package initialization"},
		{"nonconstant initializer", `func initVal() int { return 1 };var g = initVal();func F() int { return 1 }`, "unsupported package initializer"},
		{"overlap", `func F(dst []byte) []byte { return append(dst,dst[:]...) }`, "may overlap"},
		{"overlap through helper", `func view(s []byte) []byte { return s[:] };func F(dst []byte) []byte { return append(dst,view(dst)...) }`, "may overlap"},
		{"transfer before read", `func touch(s []byte)[]byte{return append(s,9)};func size(s []byte)int{return len(s)};func F(s []byte)([]byte,int){var n int;s,n=touch(s),size(s);return s,n}`, "another value"},
		{"transfer before alias read", `func grow(s []byte)[]byte{s=append(s,1);s[0]=9;return s};func read(s []byte)byte{return s[0]};func F(s []byte)([]byte,byte){s=append(s,0);return grow(s),read(s)}`, "another value"},
		{"transfer twice", `func F(s []byte)[]byte{s,s=append(s,1),append(s,2);return s}`, "another value"},
		{"transfer after read", `func F(s []byte)(int,[]byte){return len(s),append(s,9)}`, "another value"},
		{"transfer in return", `func F(s []byte)([]byte,int){return append(s,9),len(s)}`, "another value"},
		{"non-UTF8 panic", `func F()int{panic("\xff")}`, "UTF-8"},
		{"owning alias", `func F(dst []byte) []byte { a := dst; return append(a,1) }`, "overlapping named owners"},
		{"mutable global", `var g uint64=1;func F() uint64 { return g }`, "mutable global"},
		{"folded mutable global", `var g [3]byte;func F() int { return len(g) }`, "mutable global"},
		{"mutated marker", `import "bytes";var m = [1]byte{0};func change(){m[0]++};func F(s []byte)bool{return bytes.HasPrefix(s,m[:])}`, "global byte array"},
		{"escaping marker", `var m = [1]byte{0};func expose() []byte{return m[:]};func F() int{return len(m)}`, "global byte array"},
		{"rebinding sentinel", `import "errors";var e = errors.New("e");func change(){(e) = nil};func F() error{return e}`, "sentinel binding"},
		{"sentinel address", `import "errors";var e = errors.New("e");func change()*error{return &(e)};func F() error{return e}`, "sentinel binding"},
		{"unclassified call", `import "bytes";func F(b []byte) int{return bytes.Count(b,b)}`, "unclassified byte call"},
		{"bit width", `func F(x uint) uint { return x+1 }`, "unsupported byte parameter"},
		{"dynamic shift", `func F(x uint64, n int) uint64 { return x<<n }`, "unsupported byte operator"},
		{"multi ownership origins", `func F(a,b []byte, flag bool) []byte { if flag {return a};return b }`, "at most one input"},
		{"retroactive capacity", `func size(s []byte)int{n:=cap(s);s=make([]byte,0);return n};func F(s []byte)int{return size(s[:0])}`, "borrowed parameter"},
		{"retroactive conditional", `func F(s []byte,b bool)int{if b{s=make([]byte,0,8)};return cap(s)}`, "borrowed parameter"},
		{"retroactive helper", `func fresh()[]byte{return make([]byte,4)};func F(s []byte)int{s=fresh();return len(s)}`, "borrowed parameter"},
		{"borrowed capacity", `func F(s []byte) int { return cap(s) }`, "capacity requires owned byte storage"},
		{"borrow could expose capacity", `func F(s []byte) []byte { return s[:cap(s)] }`, "capacity requires owned byte storage"},
		{"owned might expose capacity", `func F(s []byte, n int) []byte { s=append(s,1);return s[:n] }`, "slice bound could expose spare capacity"},
		{"recursive call", `func F(s []byte) []byte { return F(s) }`, "recursive byte call"},
		{"nested owner transfer", `func F(s []byte) []byte { return append(append(s,1),2) }`, "direct owner"},
		{"public marker", `import "bytes";var Marker = [1]byte{1};func F(s []byte)bool{return bytes.HasPrefix(s,Marker[:])}`, "global byte array must be private"},
		{"range assignment to sentinel", `import "errors";var bad=errors.New("bad");func change(){for _,bad=range []error{nil}{}};func F() error{return bad}`, "sentinel binding cannot be reassigned"},
		{"local array range", `func F() int{a:=[2]byte{1,2};n:=0;for i,x:=range a[:]{a[i]=0;n+=int(x)};return n}`, "range cannot retain a view of a local array"},
		{"capacity after local append", `func F()int{s:=make([]byte,0);s=append(s,1);return cap(s)}`, "capacity after append"},
		{"capacity after checked call", `func put(s []byte)[]byte{return append(s,1)};func F()int{s:=put(nil);return cap(s)}`, "capacity after append"},
		{"capacity read in checked call", `func extend(s []byte)[]byte{if cap(s)>len(s){return s};return make([]byte,len(s),len(s)+1)};func F(s []byte)[]byte{s=append(s,1);return extend(s)}`, "capacity after append"},
		{"capacity on next iteration", `func F()int{s:=make([]byte,0);for i:=0;i<2;i++{if cap(s)>0{return len(s)};s=append(s,1)};return 0}`, "capacity after append"},
		{"owned to borrowed spare", `func read(s []byte)byte{return s[:1][0]};func F()byte{s:=make([]byte,0,1);return read(s)}`, "slice bound could expose spare capacity"},
		{"forwarded owned to borrowed spare", `func read(s []byte)byte{return s[:1][0]};func forward(s []byte)byte{return read(s)};func F()byte{s:=make([]byte,0,1);return forward(s)}`, "slice bound could expose spare capacity"},
		{"nested borrowed spare", `func F(s []byte)byte{return s[:0][:1][0]}`, "slice bound could expose spare capacity"},
		{"borrowed result with spare", `func prefix(s []byte)[]byte{return s[:0]};func F(s []byte)byte{return prefix(s)[:1][0]}`, "slice bound could expose spare capacity"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := byteSource(t, tc.source)
			err := Generate(Options{Dir: dir, Exports: "F", Backend: "rust", Check: true, Bytes: true})
			if err == nil || !strings.Contains(err.Error(), tc.diagnostic) {
				t.Fatalf("want %q, got %v", tc.diagnostic, err)
			}
		})
	}
}

func TestByteCheckBoundedBorrowFromOwner(t *testing.T) {
	dir := byteSource(t, `
func read(s []byte) byte { return s[:len(s)][0] }
func F() byte { s:=make([]byte,1,2); return read(s) }
`)
	if err := Generate(Options{Dir: dir, Exports: "F", Backend: "rust", Check: true, Bytes: true}); err != nil {
		t.Fatal(err)
	}
}

const mvccExports = "EncodedLen,Encode,Append,Decode,DecodeAppend,InNamespace,VersionAffinityPrefix,VersionPrefix,ExactVersionRange,AppendNamespaceLower,AppendNamespaceUpper,AppendLogicalPrefixLower,AppendLogicalPrefixUpper,AppendKeyVersionsLower,AppendKeyVersionsUpper"

func TestByteCheckMVCC(t *testing.T) {
	dir := os.Getenv("GOANY_BYTE_CODEC_DIR")
	if dir == "" {
		t.Skip("set GOANY_BYTE_CODEC_DIR to an immutable MVCC codec directory")
	}
	plan, err := checkByteLibrary(dir, mvccExports)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Order) != 20 || len(plan.Globals) != 5 {
		t.Fatalf("want 20 bodies and five immutable bindings, got %d and %d", len(plan.Order), len(plan.Globals))
	}
}

func BenchmarkByteCheck(b *testing.B) {
	dir, exports := os.Getenv("GOANY_BYTE_CODEC_DIR"), mvccExports
	if dir == "" {
		dir, exports = byteSource(b, byteFixture), "Count,Append,Prefix,Fresh"
	}
	pkg, err := loadLibraryPackage(dir)
	if err != nil {
		b.Fatal(err)
	}
	b.Run("TypedLoad", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if _, err := loadLibraryPackage(dir); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("Selection", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if _, err := newBytePlan(pkg, exports); err != nil {
				b.Fatal(err)
			}
		}
	})
}
