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
