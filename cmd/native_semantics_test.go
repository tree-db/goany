package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"
)

func nativeSemanticsCommand(t *testing.T, dir, program string, args ...string) []byte {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, program, args...)
	cmd.Dir = dir
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	output, err := cmd.Output()
	if err != nil {
		t.Fatalf("%s %v: %v\n%s%s", program, args, err, output, stderr.Bytes())
	}
	return output
}

func nativeSemanticsExecutable(path string) string {
	if runtime.GOOS == "windows" {
		return path + ".exe"
	}
	return path
}

func nativeSemanticsCLI(t *testing.T, fixture string) (cli, source, out string) {
	t.Helper()
	root := t.TempDir()
	cli = nativeSemanticsExecutable(filepath.Join(root, "goany"))
	nativeSemanticsCommand(t, ".", "go", "build", "-o", cli, ".")
	source = filepath.Join(root, "source")
	if err := os.Mkdir(source, 0755); err != nil {
		t.Fatal(err)
	}
	for name, contents := range map[string]string{
		"go.mod":  "module example.test/native-semantics\n\ngo 1.24.0\n",
		"main.go": fixture,
	} {
		if err := os.WriteFile(filepath.Join(source, name), []byte(contents), 0644); err != nil {
			t.Fatal(err)
		}
	}
	return cli, source, filepath.Join(root, "out", "fixture")
}

func nativeSemanticsDifferential(t *testing.T, fixture string, checks map[string]func(*testing.T, string), backends ...string) {
	t.Helper()
	cli, source, out := nativeSemanticsCLI(t, fixture)
	want := nativeSemanticsCommand(t, source, "go", "run", ".")
	for _, backend := range backends {
		t.Run(backend, func(t *testing.T) {
			var tool, extension string
			var opts []string
			switch backend {
			case "cpp":
				tool, extension = "g++", ".cpp"
			case "rust", "rust-refs":
				if backend == "rust-refs" {
					backend = "rust"
					opts = []string{"--optimize-refs"}
				}
				tool, extension = "rustc", ".rs"
			case "js":
				tool, extension = "node", ".js"
			default:
				t.Fatalf("unknown backend %q", backend)
			}
			if _, err := exec.LookPath(tool); err != nil {
				if os.Getenv("GOANY_NATIVE_REQUIRE_TOOLS") == "1" {
					t.Fatal(err)
				}
				t.Skipf("native tool unavailable: %v", err)
			}

			nativeSemanticsCommand(t, ".", cli, append([]string{"--source=" + source, "--output=" + out, "--backend=" + backend}, opts...)...)
			if check := checks[backend]; check != nil {
				generated, err := os.ReadFile(out + extension)
				if err != nil {
					t.Fatal(err)
				}
				check(t, string(generated))
			}
			dir := filepath.Dir(out)
			executable := nativeSemanticsExecutable(out)
			var got []byte
			switch backend {
			case "cpp":
				nativeSemanticsCommand(t, dir, tool, "-std=c++23", "-O3", out+extension, "-o", executable)
				got = nativeSemanticsCommand(t, dir, executable)
			case "rust":
				nativeSemanticsCommand(t, dir, tool, "--edition=2021", "-O", out+extension, "-o", executable)
				got = nativeSemanticsCommand(t, dir, executable)
			case "js":
				got = nativeSemanticsCommand(t, dir, tool, out+extension)
			}
			if runtime.GOOS == "windows" {
				got = bytes.ReplaceAll(got, []byte("\r\n"), []byte("\n"))
				want = bytes.ReplaceAll(want, []byte("\r\n"), []byte("\n"))
			}
			if !bytes.Equal(got, want) {
				t.Fatalf("%s stdout differs from Go\n got: %q\nwant: %q", backend, got, want)
			}
		})
	}
}

func TestNativeCppZeroLocals(t *testing.T) {
	const fixture = `package main

import "fmt"

func dot(a, b []float32) float32 {
	var sum float32
	n := len(a)
	if len(b) < n {
		n = len(b)
	}
	for i := 0; i < n; i++ {
		sum += a[i] * b[i]
	}
	return sum
}

func main() {
	var a, b int
	var initialized int = 17
	var empty []float32
	fmt.Println(a)
	fmt.Println(b)
	fmt.Println(initialized)
	fmt.Println(len(empty))
	fmt.Println(int(dot(empty, []float32{1})))
	for i := 0; i < 24; i++ {
		fmt.Println(int(dot([]float32{float32(i), 2, 3}, []float32{2, 3})))
		fmt.Println(int(dot([]float32{2}, empty)))
	}
}
`
	nativeSemanticsDifferential(t, fixture, map[string]func(*testing.T, string){
		"cpp": func(t *testing.T, generated string) {
			for _, declaration := range []string{
				`float sum\s*\{\s*\};`,
				`\ba\s*\{\s*\};`,
				`\bb\s*\{\s*\};`,
				`std::vector<float> empty\s*\{\s*\};`,
				`\binitialized\s*=\s*17;`,
			} {
				if !regexp.MustCompile(declaration).MatchString(generated) {
					t.Errorf("C++ declaration missing %q", declaration)
				}
			}
		},
	}, "cpp")
}

func TestNativeBitClear(t *testing.T) {
	const fixture = `package main

import "fmt"

const high uint32 = 0x80000000
const lengthMask uint32 = 0x007fffff

func encode(n uint32, sub uint8) uint32 {
	n &^= ^lengthMask
	out := n | uint32(sub&127)<<23
	if sub&128 != 0 {
		out |= high
	}
	return out
}

func index() int {
	fmt.Println("index")
	return 0
}

func mask() uint32 {
	fmt.Println("mask")
	return 7
}

func main() {
	for i := 0; i < 256; i++ {
		word := encode(0xffffffff, uint8(i))
		if word&high != 0 {
			fmt.Println(word)
		}
		fmt.Println(word &^ ^lengthMask)
		fmt.Println((word >> 23) & 255)
	}
	values := []uint32{255, 8}
	values[index()] &^= mask()
	values[index()] &^= values[1]
	fmt.Println(values[0])
	low := uint8(255)
	low &^= 128
	fmt.Println(int(low &^ 3))
}
`
	nativeSemanticsDifferential(t, fixture, nil, "cpp", "rust", "js")
}

func TestNativeCppSignedBitClear(t *testing.T) {
	const fixture = `package main

import "fmt"

const negative = -1 &^ 1
type item struct{X int}
func signal(n int) uint32 {fmt.Println(n);return uint32(n)}
func main() {
    x := uint8(255)
    y := x + 1
    y &^= 1
    fmt.Println(int(y))
    var word uint = 7
    word &^= 1
    words := []uint{7}
    words[0] &^= 2
    fmt.Println(word)
    fmt.Println(words[0])
    small := uint8(1)
    fmt.Println(small << 1)
    fmt.Println(uint8(255) &^ small)
    fmt.Println(int8(-4) >> small)
    items:=[]item{{X:7}}
    fmt.Println(items[0].X)
    fmt.Println(signal(7) &^ signal(2))
	if negative < 0 {
		fmt.Println(negative)
	}
}
`
	nativeSemanticsDifferential(t, fixture, map[string]func(*testing.T, string){
		"cpp": func(t *testing.T, code string) {
			if regexp.MustCompile(`\buint\s+word\b`).MatchString(code) {
				t.Fatal("generated declaration relies on a nonstandard uint alias")
			}
		},
	}, "cpp")
}

func TestNativeCppBitClearReallocation(t *testing.T) {
	const fixture = `package main

import "fmt"

func main() {
	a := []byte{7}
	index := func() int { fmt.Println("index"); return 0 }
	grow := func() byte { fmt.Println("grow"); a = append(a, 2); return 1 }
	a[index()] &^= grow()
	fmt.Println(int(a[0]))
	fmt.Println(len(a))
}
`
	nativeSemanticsDifferential(t, fixture, nil, "cpp")
}

func TestNativeCppRejectsUnstableBitClear(t *testing.T) {
	fixture := "package main\nfunc main() { a := [][]byte{[]byte{1}}; a[0][0] &^= 1 }\n"
	cli, source, out := nativeSemanticsCLI(t, fixture)
	cmd := exec.Command(cli, "--source="+source, "--output="+out, "--backend=cpp")
	got, err := cmd.CombinedOutput()
	if err == nil || !regexp.MustCompile(`main\.go:2:[0-9]+: C\+\+ &\^= requires a stable slice`).Match(got) {
		t.Fatalf("expected positioned diagnostic, got %v\n%s", err, got)
	}
}

func TestNativeCppRejectsIndexedAppendCallback(t *testing.T) {
	const fixture = `package main
func main() {
	rows := [][]byte{{7}}
	update := func() byte { rows[0][0] = 9; return 2 }
	copied := append(rows[0], update())
	println(copied[0])
}
`
	cli, source, out := nativeSemanticsCLI(t, fixture)
	cmd := exec.Command(cli, "--source="+source, "--output="+out, "--backend=cpp")
	got, err := cmd.CombinedOutput()
	if err == nil || !regexp.MustCompile(`main\.go:5:[0-9]+: C\+\+ byte append to indexed destination`).Match(got) {
		t.Fatalf("expected positioned diagnostic, got %v\n%s", err, got)
	}
}

func TestNativeCppRejectsIndexedFieldAppendCallback(t *testing.T) {
	const fixture = `package main
type Item struct{ Bytes []byte }
func main() {
	items := make([]Item, 1)
	items[0].Bytes = []byte{1}
	update := func() byte { items[0].Bytes[0] = 9; return 2 }
	copied := append(items[0].Bytes, update())
	println(copied[0])
}
`
	cli, source, out := nativeSemanticsCLI(t, fixture)
	cmd := exec.Command(cli, "--source="+source, "--output="+out, "--backend=cpp")
	got, err := cmd.CombinedOutput()
	if err == nil || !regexp.MustCompile(`main\.go:7:[0-9]+: C\+\+ byte append to indexed destination`).Match(got) {
		t.Fatalf("expected positioned diagnostic, got %v\n%s", err, got)
	}
}

func TestNativeWideBitClear(t *testing.T) {
	const fixture = `package main

import "fmt"

func main() {
	shifted := uint32(1) << 2
	fmt.Println(^shifted)
	var x uint64 = 0xffffffffffffffff
	var lo uint64 = 1
	var narrow uint8 = (1<<40 | 7) &^ (1<<40)
	fmt.Println(int(narrow))
	y := uint64(1<<40) &^ uint64(1)
	fmt.Println(y)
	z := uint32(0xffffffff) &^ uint32(1)
	fmt.Println(z)
	fmt.Println((1 << 40) &^ lo)
	fmt.Println(x &^ (1 << 40))
	fmt.Println(x &^ (1<<40 | lo))
	x &^= (1 << 40)
	fmt.Println(x)
	fmt.Println(x &^ 0x80000000)
	x &^= 0x80000000
	fmt.Println(x)
}
`
	nativeSemanticsDifferential(t, fixture, nil, "cpp", "rust")
}

func TestNativeCppShiftedMasks(t *testing.T) {
	const fixture = `package main
import "fmt"
func main() {
	var x uint64 = 1
	n := 40
	fmt.Println(1<<n &^ x)
	x = 1<<n | 3
	x &^= 1<<n
	fmt.Println(x)
	n = 64
	fmt.Println(x &^ (1 << n))
	fmt.Println(x >> (1 << 40))
	fmt.Println(x &^ (x << (1 << 40)))
	var neg int64 = -1
	fmt.Println(neg >> n)
}
`
	nativeSemanticsDifferential(t, fixture, nil, "cpp")
}

func TestNativeJavaScriptRejectsWideBitClear(t *testing.T) {
	for _, tc := range []struct {
		name, body, diagnostic string
	}{
		{"expression", "return x &^ y", "JavaScript &^ requires a fixed-width integer of 32 bits or fewer"},
		{"unsafe constant", "return ^uint64(0) - ^uint64(1)", "JavaScript ^ requires a fixed-width integer of 32 bits or fewer"},
		{"machine-width", "return uint64(^int(x))", "JavaScript ^ requires a fixed-width integer of 32 bits or fewer"},
		{"complement", "return ^x", "JavaScript ^ requires a fixed-width integer of 32 bits or fewer"},
		{"assignment", "x &^= y; return x", "JavaScript &^= requires a fixed-width integer of 32 bits or fewer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := "package main\nfunc clear(x, y uint64) uint64 { " + tc.body + " }\n" +
				"func main() { clear(1099511627775, 4294967296) }\n"
			cli, source, out := nativeSemanticsCLI(t, fixture)
			cmd := exec.Command(cli, "--source="+source, "--output="+out, "--backend=js")
			got, err := cmd.CombinedOutput()
			want := regexp.MustCompile(`main\.go:2:[0-9]+: ` + regexp.QuoteMeta(tc.diagnostic))
			if err == nil || !want.Match(got) {
				t.Fatalf("expected positioned diagnostic %q, got %v\n%s", want, err, got)
			}
		})
	}
}

func TestNativeCppByteAppend(t *testing.T) {
	const fixture = `package main

import "fmt"

type cipherByte byte

func appendEscaped(dst, logical []byte) []byte {
	for _, b := range logical {
		if b == 0 {
			dst = append(dst, 0, 255)
		} else {
			dst = append(dst, b)
		}
	}
	return dst
}

func destination() []byte {
	fmt.Println("destination")
	return []byte{42}
}

func element(n byte) byte {
	fmt.Println(int(n))
	return n
}

func main() {
	rows := [][]byte{[]byte{1, 2}}
	extended := append(rows[0], byte(len(rows[0])))
	fmt.Println(int(extended[2]))
	for i := 0; i < 256; i++ {
		buf := appendEscaped([]byte{42}, []byte{0, byte(i), 255, 0})
		for j := 0; j < len(buf); j++ {
			fmt.Println(int(buf[j]))
		}
	}
	a := []byte{7}
	update := func() byte { a[0] = 9; return 2 }
	wide := append(a, (1<<40)>>40, 3)
	fmt.Println(int(wide[1]))
	copied := append(a, update())
	fmt.Println(int(copied[0]))
	fmt.Println(len(a))
	updateSpread := func() []byte { a[0] = 11; return []byte{12} }
	spread := append(a, updateSpread()...)
	fmt.Println(int(spread[0]))
	fmt.Println(len(a))
	dst := []byte{33}
	other := append(dst, 0, 255)
	fmt.Println(len(dst))
	fmt.Println(len(other))
	fmt.Println(int(dst[0]))
	fmt.Println(int(other[2]))
	converted := []byte{0}
	for i := 0; i < 4; i++ {
		converted = append(converted, byte(i))
	}
	fmt.Println(len(converted))
	ordered := append(destination(), element(0), element(255))
	tail := []byte{17, 19}
	ordered = append(ordered, nil...)
	empty := append(destination(), (nil)...)
	fmt.Println(len(empty))
	ordered = append(ordered, tail...)
	ordered = append(ordered, "ok"...)
	ordered = append(ordered, "a\x00z"...)
	ordered = append(ordered, 99)
	ordered = append(ordered, ordered...)
	for _, b := range ordered {
		fmt.Println(int(b))
	}
	lengths:=[]byte{3}
    lengths=append(lengths,byte(len(lengths)))
    fmt.Println(int(lengths[1]))
    named := []cipherByte{3}
	named = append(named, 0, 255)
	for _, b := range named {
		fmt.Println(int(b))
	}
}
`
	nativeSemanticsDifferential(t, fixture, map[string]func(*testing.T, string){
		"cpp": func(t *testing.T, generated string) {
			for _, appendForm := range []string{
				`other\s*=\s*goany_append_bytes\(\s*std::tuple\s*\{\s*std::forward_as_tuple\(`,
				`dst\s*=\s*goany_append_bytes_in_place\(`,
				`lengths\s*=\s*goany_append_bytes_in_place\(`,
				`converted\s*=\s*goany_append_bytes_in_place\(`,
			} {
				if !regexp.MustCompile(appendForm).MatchString(generated) {
					t.Errorf("C++ byte append missing %q", appendForm)
				}
			}
		},
	}, "cpp")
}

func TestNativeJavaScriptFloat32(t *testing.T) {
	const fixture = `package main

import "fmt"

const globalThis = 2
type sample float32

func accumulate32(values []float32, weights []float32) float32 {
	var sum float32 = 0
	for i := 0; i < len(values); i++ {
		sum += values[i] * weights[i]
	}
	return sum
}

func accumulate64(values []float64, weights []float64) float64 {
	var sum float64 = 0
	for i := 0; i < len(values); i++ {
		sum += values[i] * weights[i]
	}
	return sum
}

func index32() int {
	fmt.Println("index")
	return 0
}

func main() {
	var d float64 = 16777217
    fmt.Println(int((float32)(d)))
    var neg float32 = -16777217
	fmt.Println(int(neg))
	var y0 float32 = 16777216
	y0 += -16777217
	fmt.Println(int(y0))
	fmt.Println(globalThis)
	Math := float32(1)
	Math += 2
	fmt.Println(int(Math))
	fmt.Println(int(Math * Math))
	var shifted float32 = 1 << 40
	fmt.Println(int(shifted))
	shifted += 1 << 40
	fmt.Println(int(shifted))
	fmt.Println(accumulate32([]float32{16777216, 1, -16777216}, []float32{1, 1, 1}))
	fmt.Println(accumulate64([]float64{16777216, 1, -16777216}, []float64{1, 1, 1}))
	fmt.Println(accumulate32([]float32{}, []float32{}))
	// Without the explicit conversion Go can fuse the multiplication
	// and addition on arm64. Test separate rounding on every architecture.
	var factor float32 = 4097
	var sum32 float32 = -16785408
	sum32 += float32(factor * factor)
	fmt.Println(sum32)

	const negative float32 = -2
	fmt.Println(int(-negative))
	const k = 16777217
	cancel := float32(-16777216)
	cancel += k
	fmt.Println(int(cancel))
	a := float32(1.00000011920928955078125)
	product := a * a
	fmt.Println(product == float32(1.0000002384185791015625))
	fmt.Println(a*a == float32(1.0000002384185791015625))

	x := sample(16777216)
	x += 1
	x -= 16777216
	fmt.Println(x)
	y := float64(16777217)
	fmt.Println(int(float32(y)))
	parts := []float32{16777216}
	parts[index32()] += 1
	fmt.Println(int(parts[0]))
}
`
	nativeSemanticsDifferential(t, fixture, map[string]func(*testing.T, string){
		"js": func(t *testing.T, generated string) {
			// Prettier removes redundant parentheses around the product.
			if !regexp.MustCompile(`\$goanyMath\.fround\(sum \+ \(?\$goanyMath\.fround\(values\[i\] \* weights\[i\]\)\)?\)`).MatchString(generated) {
				t.Fatal("float32 accumulation omits rounding of the multiplication or the sum")
			}
			if !regexp.MustCompile(`sum \+= values\[.*\] \* weights\[`).MatchString(generated) {
				t.Fatal("float64 accumulation no longer uses ordinary Number arithmetic")
			}
		},
	}, "js")
}

func TestNativeRustStringMapLookup(t *testing.T) {
	const fixture = `package main

import "fmt"

type Counters struct { M map[string]int }

func source() map[string]int {
	fmt.Println("source")
	m := make(map[string]int)
	m["a"] = 23
	return m
}

func main() {
	s := Counters{M: make(map[string]int)}
	s.M["a"] = 42
	for k, v := range s.M {
		s.M[k] = v + 1
	}
	fmt.Println(s.M["a"])
	s.M["b"] = 43
	for _, v := range s.M {
		fmt.Println(v)
		clear(s.M)
		continue
	}
	s.M["a"] = 1
	s.M["b"] = 2
	count := 0
	for k := range s.M {
		delete(s.M, "a")
		delete(s.M, "b")
		count++
		fmt.Println(len(k))
	}
	fmt.Println(count)
	removed := make(map[int]int)
	removed[1] = 11
	removed[2] = 11
	wipe := func() { clear(removed) }
	for _, v := range removed {
		fmt.Println(v)
		wipe()
	}
	for _, v := range source() {
		fmt.Println(v)
	}
	m := make(map[string]int)
	deep := make(map[string]map[string]map[string]int)
	deep["a"] = make(map[string]map[string]int)
	deep["a"]["b"] = make(map[string]int)
	deep["a"]["b"]["c"] = 3
	fmt.Println(deep["a"]["b"]["c"])
	nested := make(map[string]map[string]int)
	nested["outer"] = make(map[string]int)
	nested["outer"]["inner"] = 17
	fmt.Println(nested["outer"]["inner"])
	m["hello"] = 42
	mutate := func() string { m["hello"] = 43; return "hello" }
	fmt.Println(m[mutate()])
	limits := make(map[string]int8)
	limits["min"] = -128
	fmt.Println(limits["min"])
	if len(m)>0 {
		v,m:=m["hello"]
		fmt.Println(v)
		fmt.Println(m)
	}
	_,exists:=m["hello"]
	fmt.Println(exists)
	first,_:=m["hello"]
	fmt.Println(first)
	value, ok := m["hello"]
	fmt.Println(value)
	fmt.Println(ok)
	missing := "missing"
	value, ok = m[missing]
	fmt.Println(value)
	fmt.Println(ok)
	for _, v := range m {
		fmt.Println(v)
	}
	for k, v := range m {
		m[k] = v + 1
	}
	fmt.Println(m["hello"])
	clear(m)
	fmt.Println(len(m))
}
`
	nativeSemanticsDifferential(t, fixture, map[string]func(*testing.T, string){"rust": func(t *testing.T, code string) {
		if !strings.Contains(code, "hashMapLen(&(m))") {
			t.Fatal("expected len to borrow without cloning")
		}
		if strings.Contains(code, "hashMapGet(m.clone()") || !strings.Contains(code, "hashMapGet(&(m),") {
			t.Fatal("expected borrowed map lookups in both modes")
		}
	}}, "rust", "rust-refs")
}

func TestNativeRustTransitiveCapture(t *testing.T) {
	const fixture = `package main
import "fmt"
func main() {
	count := 0
	inc := func() { count++ }
	twice := func() { inc(); inc() }
	twice()
	fmt.Println(count)
	twice()
	fmt.Println(count)
	x := 7
	f := func() int { return x }
	g := func() int { return f() }
	if x > 1 {
		x := 2
		fmt.Println(x)
		fmt.Println(g())
	}
}
`
	nativeSemanticsDifferential(t, fixture, nil, "rust", "rust-refs")
}

func TestNativeRustCommaOKTemporary(t *testing.T) {
	const fixture = `package main
import "fmt"
func main() {
	m := make(map[string]int)
	value, __goany_map_2 := m["missing"]
	fmt.Println(value)
	fmt.Println(__goany_map_2)
}
`
	nativeSemanticsDifferential(t, fixture, nil, "rust", "rust-refs")
}

func TestNativeRustMapKeyEvaluation(t *testing.T) {
	const fixture = `package main

import "fmt"

func key(s string) string {
	fmt.Println(s)
	return s
}

func main() {
	for i := (0); i < 2; i += 0 { fmt.Println(i); break }
	for i := (2); i > 0; i -= 0x0 { fmt.Println(i); break }
	bound := 6
	for i := 0; i < (bound); i++ { fmt.Println(i); bound = 1 }
	n := 5
	for j := 0; j < n & 3 + 3 &^ 1; j++ { fmt.Println(j) }
	const v = 7
	counter := 0
	inc := func() { counter++; fmt.Println(counter) }
	inc()
	fmt.Println(counter)
	inc()
	x:=7
	f:=func() int{return x}
	if x>1 { x:=2; fmt.Println(x);fmt.Println(f()) }
	literal := map[string]uint32{"a": v}
	fmt.Println(literal["a"])
	deep := make(map[string]map[string]map[string]int)
	deep["a"] = make(map[string]map[string]int)
	deep["a"]["b"] = make(map[string]int)
	deep["a"]["c"] = make(map[string]int)
	deep["a"]["b"]["existing"] = 5
	k := "b"
	change := func() int { k = "c"; return 9 }
	deep["a"][k]["leaf"] = change()
	fmt.Println(k)
	fmt.Println(len(deep["a"]["b"]))
	fmt.Println(len(deep["a"]["c"]))
	deep[key("a")][key("b")][key("next")] = change()
	fmt.Println(deep["a"]["b"]["next"])
	slices := make(map[string][]int)
	slices["first"] = []int{1}
	slices[key("first")][0] = change()
	fmt.Println(slices["first"][0])
	slices["first"][0] = (func() int { local := 2; return local })()
	fmt.Println(slices["first"][0])
	masks := make(map[string]map[string]uint32)
	masks["a"] = make(map[string]uint32)
	mask := func() uint32 { return 1 }
	masks["a"]["literal"] = v
	fmt.Println(masks["a"]["literal"])
	num, foundNum := masks["a"]["literal"]
	fmt.Println(num)
	fmt.Println(foundNum)
	simple := make(map[string]uint32)
	simple["literal"] = v
	fmt.Println(simple["literal"])
	masks["a"]["b"] = mask()
	bits, present := masks["a"]["b"]
	fmt.Println(bits)
	fmt.Println(present)
	nums := make(map[int]map[int]int)
	nums[1] = make(map[int]int)
	nums[1][2] = 3
	fmt.Println(nums[1][2])
	fmt.Println(nums[7][9])
	fmt.Println(nums[1][9])
	fmt.Println(deep["missing"]["k"]["z"])
	missing, exists := deep[key("absent")][key("inner")][key("end")]
	fmt.Println(missing)
	fmt.Println(exists)
	missing, exists = nums[7][9]
	fmt.Println(missing)
	fmt.Println(exists)
	missing, exists = nums[1][2]
	fmt.Println(missing)
	fmt.Println(exists)
	flat := make(map[string]int)
	flat["hit"] = 6
	keys := []string{"first"}
	index := func() int {fmt.Println("index"); return 0}
	flat[keys[index()]] = 3
	fmt.Println(flat["first"])
	str := "abc"
	bytes := make(map[string]byte)
	bytes["x"] = str[0]
	fmt.Println(bytes["x"])
	indices := make(map[int]int)
	i := 0
	move := func() int { i = 1; return 9 }
	indices[int(i)] = move()
	fmt.Println(indices[1])
	write := func() int { flat["other"] = 7; return 42 }
	flat["value"] = write()
	fmt.Println(flat["other"])
	fmt.Println(flat["value"])
	nested := make(map[string]map[string]int)
	nested["a"] = make(map[string]int)
	next := func() string { nested["a"]["z"] = 7; return "z" }
	added, seen := nested["a"][next()]
	fmt.Println(added)
	fmt.Println(seen)
	fmt.Println(nested["a"][next()])
	outer := func() string { fmt.Println("outer"); return "a" }
	nested["a"] = make(map[string]int)
	fmt.Println(nested[outer()][next()])
	nested["a"] = make(map[string]int)
	added, seen = nested[outer()][next()]
	fmt.Println(added)
	fmt.Println(seen)
	value, found := flat[key("hit")]
	fmt.Println(value)
	fmt.Println(found)
	value, found = flat[key("miss")]
	fmt.Println(value)
	fmt.Println(found)
}
`
	nativeSemanticsDifferential(t, fixture, nil, "rust", "rust-refs")
}

func TestNativeVariableIndex(t *testing.T) {
	const fixture = `package main
import "fmt"
func main() {
	a := []uint32{7, 11}
	i := 0
	change := func() uint32 { i = 1; return 1 }
	a[int(i)] &^= change()
	fmt.Println(a[0])
	fmt.Println(a[1])
	i = 0
	a[i+0] &^= change()
	fmt.Println(a[0])
	fmt.Println(a[1])
	i = 0
	a[i] &^= change()
	fmt.Println(a[0])
	fmt.Println(a[1])
}
`
	nativeSemanticsDifferential(t, fixture, nil, "cpp", "rust", "js")
}

func TestNativeJavaScriptAssignmentOrder(t *testing.T) {
	const fixture = `package main

import "fmt"

type S struct{ Mask uint32 }

func main() {
	m:=make(map[string][]uint32)
    m["k"]=[]uint32{3}
    m["k"][0]*=2
    fmt.Println(m["k"][0])
	var max uint32 = 4294967295
	fmt.Println(float32(max+1) == 0)
	fmt.Println(float32((max+1)/2) == 0)
	fmt.Println(max &^ ((max+1)/2))
	fmt.Println(-^int64(1))
	const wide = ^(1 << 40)
	fmt.Println(wide)
	fmt.Println(^int(4294967296))
	var zero uint32
	fmt.Println(float32((zero-1)/2) > 0)
	var signed int8 = 127
	fmt.Println(float32(signed+1) == -128)
	fmt.Println(max*max &^ 2)
	var y uint32 = 1
	y &^= max*max
	fmt.Println(y)
	max *= max
	fmt.Println(max)
	var x uint32 = 7
	values := []uint32{7}
	s := S{Mask: 7}
	reset := func() uint32 { x = 3; return 1 }
	resetIndex := func() uint32 { values[0] = 3; return 1 }
	resetField := func() uint32 { s.Mask = 3; return 1 }
	x &^= reset()
	values[0] &^= resetIndex()
	s.Mask &^= resetField()
	fmt.Println(s.Mask)
	replace := func() uint32 { s = S{Mask: 11}; return 1 }
	s.Mask &^= replace()
	fmt.Println(x)
	fmt.Println(values[0])
	replaceSlice := func() uint32 { values = []uint32{11, 13}; return 1 }
	values[0] &^= replaceSlice()
	fmt.Println(values[0])
	i := 0
	changeIndex := func() uint32 { i = 1; return 1 }
	items := []S{S{Mask:7}, S{Mask:11}}
	at := func() int { fmt.Println("at"); return 0 }
	swap := func() uint32 { items[0] = S{Mask:11}; return 1 }
	items[at()].Mask &^= swap()
	fmt.Println(items[0].Mask)
	items[i].Mask &^= changeIndex()
	fmt.Println(items[0].Mask)
	fmt.Println(items[1].Mask)
	i = 0
	values[i] &^= changeIndex()
	fmt.Println(values[1])
	fmt.Println(s.Mask)
	var a uint32 = 1
	var b uint32 = 2
	x = 0
	x &= a | b
	fmt.Println(x)
	x = 7
	x &^= a ^ b
	fmt.Println(x)
}
`
	nativeSemanticsDifferential(t, fixture, nil, "js")
}

func TestNativeBitClearConstants(t *testing.T) {
	const fixture = `package main

import "fmt"

const mask = 3

func main() {
	var x uint32 = 7
	fmt.Println(x &^ mask)
	x &^= mask
	fmt.Println(x)
	var a uint8 = 255
	var b uint8 = 128
	y := a &^ b
	var z uint8 = 129
	y += z
	fmt.Println(int(y))
	__goany_index := []int{7}
	__goany_index[0] &^= 1
	fmt.Println(__goany_index[0])
}
`
	nativeSemanticsDifferential(t, fixture, nil, "cpp")
}

func TestNativeRustBitClearConstants(t *testing.T) {
	const fixture = `package main

import "fmt"

const mask = 3

func main() {
	a := make([]uint32, 1)
	a[0] = 7
	a[0] &^= uint32(0x80000000)
	fmt.Println(a[0])
	var wide uint64 = 15
	wide &^= (1<<63) | 1
	fmt.Println(wide)
	var x uint32 = 7
	fmt.Println(x &^ mask)
	x &^= mask
	fmt.Println(x)
	__goany_index := []int{7}
	__goany_index[0] &^= 1
	fmt.Println(__goany_index[0])
	n := 5
	for i := 0; i < n&^1; i++ {
		fmt.Println(i)
	}
}
`
	nativeSemanticsDifferential(t, fixture, nil, "rust")
}

func TestNativeJSWideConstant(t *testing.T) {
	const fixture = `package main

import "fmt"

func main() {
	a := uint32(3)
	b := uint32(4)
	for i := uint32(11); i <= 13; i++ {
		switch i {
		case a*b, a<<b:
			fmt.Println(i)
		default:
			fmt.Println(0)
		}
	}
	switch uint32(48) {
	case a<<b:
		fmt.Println(48)
	}
	v := 256
	w := uint8(v)
	fmt.Println(int(w >> 1))
	w >>= 1
	fmt.Println(int(w))
	count := 1
	signed := int8(v - 129)
	signed += 1
	fmt.Println(int(signed >> count))
	signed >>= count
	fmt.Println(int(signed))
	fmt.Println(int(int16(v * 128) >> 16))
	var small uint8 = (1<<60 | 7) &^ (1<<60)
	fmt.Println(int(small))
	var n uint32 = 1
	fmt.Println(n &^ ((1 << 32) - 1))
	n &^= (1 << 32) - 1
	fmt.Println(n)
}
`
	nativeSemanticsDifferential(t, fixture, nil, "js")
}

func TestNativeIntegralShiftCounts(t *testing.T) {
	const fixture = `package main
import "fmt"
func main() {
 var x uint32 = 3
 var n uint8 = 1
 const count = 2.0
 fmt.Println(x << 2.0)
 fmt.Println(x >> (count / 2))
 fmt.Println(x << (-n))
 fmt.Println(x >> (-n + 2))
}
`
	nativeSemanticsDifferential(t, fixture, nil, "cpp", "rust", "rust-refs")
}

func TestNativeRustLargeMutableClosure(t *testing.T) {
	fixture := "package main\nimport \"fmt\"\nfunc main(){ x:=0; f:=func(){\n" +
		strings.Repeat("x++\n", 600) + "}; f();fmt.Println(x);f();fmt.Println(x) }\n"
	nativeSemanticsDifferential(t, fixture, nil, "rust", "rust-refs")
}

func TestNativeRustRepeatedCaptureReads(t *testing.T) {
	fixture := "package main\nimport \"fmt\"\nfunc main(){ x:=0; sum:=0; f:=func(){x++}\n" +
		strings.Repeat("f();sum+=x\n", 1000) + "fmt.Println(sum) }\n"
	nativeSemanticsDifferential(t, fixture, nil, "rust", "rust-refs")
}

func TestNativeRustClosureExpansion(t *testing.T) {
	var src strings.Builder
	src.WriteString(`package main
import "fmt"
func main() {
 f0 := func() int { return 123457 }
`)
	for i := 1; i <= 12; i++ {
		fmt.Fprintf(&src, "f%d := func() int { return f%d() + f%d() }\n", i, i-1, i-1)
	}
	src.WriteString("fmt.Println(f12())\n}\n")
	nativeSemanticsDifferential(t, src.String(), map[string]func(*testing.T, string){
		"rust": func(t *testing.T, code string) {
			if n := strings.Count(code, "123457"); n > 128 {
				t.Fatalf("closure chain expanded the leaf %d times", n)
			}
		},
	}, "rust", "rust-refs")
}

func TestNativeWrappedShiftCount(t *testing.T) {
	const fixture = `package main
import "fmt"
func main() {
	var n uint8 = 255
	var neg int8 = -128
	var x uint32 = 7
	fmt.Println(x >> (n+1))
	fmt.Println(x &^ (1 << (n+1)))
	fmt.Println(x << (neg+neg))
	fmt.Println(x << (n*n))
	fmt.Println(x >> (uint8(0)-n))
`
	nativeSemanticsDifferential(t, fixture+"}\n", nil, "cpp", "js", "rust", "rust-refs")
	nativeSemanticsDifferential(t, fixture+`
	x >>= n+1
	fmt.Println(x)
	x <<= neg+neg
	fmt.Println(x)
}`, nil, "js")
}

func TestNativeRustWideShift(t *testing.T) {
	const fixture = `package main
import "fmt"
func count(xs []int) uint64 { return uint64(len(xs)) }
func main() {
    xs:=[]int{1,2}
    y:=uint64(1)
    fmt.Println(y << count(xs))
    __first_iter:=3
    for i:=0;i<__first_iter;i++ {fmt.Println(i)}
    for i:=(0);i<5;i++ {fmt.Println(i);i++}
    __goany_index:=[]uint32{3}
    (__goany_index)[0] &^= 1
    fmt.Println(__goany_index[0])
	var x uint32 = 7
	n := 32
	for i := x &^ (1 << n); i < 9; i++ { fmt.Println(i) }
	fmt.Println(x &^ (1 << n))
	x &^= (1 << n)
	fmt.Println(x)
	n = 33
	fmt.Println(x &^ (1 << n))
	fmt.Println(int32(-5) >> n)
	huge := uint64(1) << 32
	fmt.Println(x << huge)
	n = 1
	fmt.Println(x &^ (1 << n))
}
`
	nativeSemanticsDifferential(t, fixture, nil, "rust", "rust-refs")
}

func TestNativeRustRejectsCompoundMapWrite(t *testing.T) {
	fixture := "package main\nfunc main() { m := make(map[string]uint32); m[\"k\"] = 5; m[\"k\"] += 2 }\n"
	cli, source, out := nativeSemanticsCLI(t, fixture)
	cmd := exec.Command(cli, "--source="+source, "--output="+out, "--backend=rust")
	got, err := cmd.CombinedOutput()
	if err == nil || !regexp.MustCompile(`main\.go:2:[0-9]+: Rust compound map assignments are unsupported`).Match(got) {
		t.Fatalf("expected positioned diagnostic, got %v\n%s", err, got)
	}
}

func TestNativeRustMapCallReferences(t *testing.T) {
	const fixture = `package main
import "fmt"
func key(a []int) int { return a[0] }
func value(a []int) int { return a[1] }
type State struct { Maps []map[int]int; Count int }
func size(m map[int]int) int { return len(m) }
func main() {
	a := []int{2, 42}
	m := make(map[int]int)
	m[key(a)] = value(a)
	s := make([]map[int]int, 1)
	s[0] = m
	for range s[0] { fmt.Println(size(s[0])) }
	state := State{Maps:s, Count:0}
	for range state.Maps[0] { state.Count++ }
	fmt.Println(state.Count)
	fmt.Println(m[key(a)])
	v, ok := m[key(a)]
	fmt.Println(v)
	fmt.Println(ok)
}
`
	nativeSemanticsDifferential(t, fixture, nil, "rust", "rust-refs")
}

func TestNarrowMaskIntermediates(t *testing.T) {
	const fixture = `package main
import "fmt"
func main(){
 var x uint8=255
 var n uint8=2
 fmt.Println(int(x &^ ((x+1)/2)))
 fmt.Println(int(x &^ ((^n)/2)))
 fmt.Println(int(x &^ ((-n)/2)))
 var w uint16=65535
 fmt.Println(int(w &^ ((w*w)/2)))
}
`
	nativeSemanticsDifferential(t, fixture, nil, "cpp", "js")
}

func TestNativeRustClosureValue(t *testing.T) {
	const fixture = `package main
import "fmt"
func main(){ f:=func() int{return 7}; g:=f; fmt.Println(g()) }
`
	nativeSemanticsDifferential(t, fixture, nil, "rust", "rust-refs")
}

func TestNativeRustRejectsRebinding(t *testing.T) {
	for _, tc := range []struct{ body, reason string }{
		{"x:=0; f:=func(){" + strings.Repeat("x++;", 300) + "};" + strings.Repeat("f();", 1000) + "println(x)", "Rust captured closure expansion exceeds 1 MiB"},
		{"m:=map[int]int{1:10,2:20}; sum:=0; for _,v:=range m { sum+=v; m=make(map[int]int) }; println(sum)", "collection mutation during iteration"},
		{"type T struct{ M map[int]int }; s:=T{M:make(map[int]int)}; for _,v:=range s.M { println(v); s.M=make(map[int]int) }", "Rust cannot rebind a ranged map"},
		{"type T struct{ Maps []map[int]int }; s:=T{Maps:make([]map[int]int,1)}; for range s.Maps[0]{s.Maps=make([]map[int]int,1)}", "Rust cannot mutate a collection during an indexed map range"},
		{"type T struct{ M map[int]int; N int }; s:=make([]T,1); for range s[0].M{s[0].N++}", "Rust cannot mutate a collection during an indexed map range"},
		{"m:=make(map[int]map[int]int); for _,v:=range m[0]{println(v);m[0][1]=5}", "Rust cannot mutate a collection during an indexed map range"},
		{"m:=make(map[int]int); reset:=func(){m=make(map[int]int)}; again:=func(){ reset() }; for _,v:=range m{println(v);again()}", "Rust cannot rebind a ranged map"},
		{"f:=func()int{return 1}; f=func()int{return 2}; println(f())", "Rust cannot reassign a local closure"},
	} {
		cli, source, out := nativeSemanticsCLI(t, "package main\nfunc main(){"+tc.body+"}\n")
		cmd := exec.Command(cli, "--source="+source, "--output="+out, "--backend=rust")
		got, err := cmd.CombinedOutput()
		if err == nil || !strings.Contains(string(got), tc.reason) {
			t.Fatalf("expected %s, got %v\n%s", tc.reason, err, got)
		}
	}
}

func TestNativeRustRejectsMapArgument(t *testing.T) {
	const fixture = `package main
func change(m map[int]int) { delete(m, 1) }
func main() {
	s := make([]map[int]int, 1)
	for range s[0] { change(s[0]) }
}
`
	cli, source, out := nativeSemanticsCLI(t, fixture)
	got, err := exec.Command(cli, "--source="+source, "--output="+out, "--backend=rust").CombinedOutput()
	if err == nil || !strings.Contains(string(got), "potentially mutating call") {
		t.Fatalf("expected indexed map call diagnostic, got %v\n%s", err, got)
	}
}
