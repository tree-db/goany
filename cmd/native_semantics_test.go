package main

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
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

func nativeSemanticsCLI(t *testing.T, fixture string) (cli, source, out string) {
	t.Helper()
	root := t.TempDir()
	cli = filepath.Join(root, "goany")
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
			switch backend {
			case "cpp":
				tool, extension = "g++", ".cpp"
			case "rust":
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

			nativeSemanticsCommand(t, ".", cli, "--source="+source, "--output="+out, "--backend="+backend)
			if check := checks[backend]; check != nil {
				generated, err := os.ReadFile(out + extension)
				if err != nil {
					t.Fatal(err)
				}
				check(t, string(generated))
			}
			dir := filepath.Dir(out)
			var got []byte
			switch backend {
			case "cpp":
				nativeSemanticsCommand(t, dir, tool, "-std=c++23", "-O3", out+extension, "-o", out)
				got = nativeSemanticsCommand(t, dir, out)
			case "rust":
				nativeSemanticsCommand(t, dir, tool, "--edition=2021", "-O", out+extension, "-o", out)
				got = nativeSemanticsCommand(t, dir, out)
			case "js":
				got = nativeSemanticsCommand(t, dir, tool, out+extension)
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
	out := n | uint32(sub & 127) << 23
	if sub & 128 != 0 {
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
		if word & high != 0 {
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

func TestNativeJavaScriptRejectsWideBitClear(t *testing.T) {
	for _, tc := range []struct {
		name, body, diagnostic string
	}{
		{"expression", "return x &^ y", "JavaScript &^ requires a fixed-width integer of 32 bits or fewer"},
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
	for i := 0; i < 256; i++ {
		buf := appendEscaped([]byte{42}, []byte{0, byte(i), 255, 0})
		for j := 0; j < len(buf); j++ {
			fmt.Println(int(buf[j]))
		}
	}
	ordered := append(destination(), element(0), element(255))
	tail := []byte{17, 19}
	ordered = append(ordered, tail...)
	ordered = append(ordered, "ok"...)
	ordered = append(ordered, 99)
	ordered = append(ordered, ordered...)
	for _, b := range ordered {
		fmt.Println(int(b))
	}
	named := []cipherByte{3}
	named = append(named, 0, 255)
	for _, b := range named {
		fmt.Println(int(b))
	}
}
`
	nativeSemanticsDifferential(t, fixture, nil, "cpp")
}
