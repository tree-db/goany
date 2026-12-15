package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestLibrary(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "source")
	if err := os.Mkdir(source, 0755); err != nil {
		t.Fatal(err)
	}
	tool := filepath.Join(dir, "goany.exe")
	write := func(name, s string) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(s), 0644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	run := func(name string, args ...string) {
		t.Helper()
		c := exec.Command(name, args...)
		c.Dir = dir
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("%s %v: %v %s", name, args, err, out)
		}
	}
	if out, err := exec.Command("go", "build", "-o", tool, ".").CombinedOutput(); err != nil {
		t.Fatalf("CLI: %v %s", err, out)
	}
	write("source/go.mod", "module example.org/lib\n\ngo 1.24\n")
	// A Go package with assembler declarations needs a non-Go source file.
	write("source/external.s", "// external implementation supplied by the client\n")
	src := `package selected
 const high uint32=0x80000000
 type Value struct { Length uint32 }
 func helper(n uint32) uint32 {return n &^ high}
 func Strip(v Value) uint32 {x:=v.Length; if x&high!=0{x &^= high};return helper(x)}
 func Add(n uint32)uint32{return n+1}
 func native(x uint32)uint32
 func Use(x uint32)uint32{return native(x)}
 func unrelated(){ ch:=make(chan int); close(ch) }
 `
	write("source/source.go", src)
	stem := filepath.Join(dir, "selected")
	generate := func(backend, exports, want string, extra ...string) {
		t.Helper()
		args := []string{"-source", source, "-library", "-backend", backend, "-exports", exports, "-output", stem}
		output, err := exec.Command(tool, append(args, extra...)...).CombinedOutput()
		if (err != nil) != (want != "") || !strings.Contains(string(output), want) || bytes.Contains(output, []byte("panic:")) {
			t.Fatalf("%v: expected %q got %v %s", args, want, err, output)
		}
	}
	generate("cpp", "Strip", "", "-check-sema")
	generate("cpp", "Missing", "invalid")
	generate("cpp", "Strip,Strip", "duplicate")
	for _, bad := range []struct{ decl, reason string }{
		{"func Bad(x string)string{return x}", "unsupported library type"},
		{"func Bad(x Value)bool{return x==x}", "struct comparison"},
		{"func Bad(f func()bool)bool{return f()}", "dynamic"},
		{"func Bad()bool{unrelated();return true}", "unsupported"},
		{"func Bad(x uint32) uint32 { go unrelated();return x }", "unsupported"},
		{"var x uint32;func Bad()uint32{return x}", "global state"},
		{"func init(){};func Bad()bool{return true}", "initialization"},
		{"func Bad(x uint32)uint32{return missing(x)}", "undefined"},
		{"func Bad(x uint32)uint32{return x/2}", "operator"},
		{"func Bad(x uint32)uint32{return Bad2(x)};func Bad2(x uint32)uint32", "requires a Go body"},
	} {
		write("source/source.go", src+bad.decl)
		generate("cpp", "Bad", bad.reason)
	}
	if _, err := os.Stat(stem + ".hpp"); !os.IsNotExist(err) {
		t.Fatal("selection emitted an artifact")
	}
	write("source/source.go", src)
	generate("cpp", "Use", "requires a Go body")
	const bind = `{"go":"native","native":"external_mask","params":["uint32"],"result":"uint32"}`
	for _, bad := range []string{strings.Replace(bind, "{", `{"native":"alias",`, 1), strings.Replace(bind, "native", "missing", 1), bind + "," + bind, strings.Replace(bind, "uint32", "uint16", 1), strings.Replace(bind, "external_mask", "bad;code", 1)} {
		path := write("bindings.json", "["+bad+"]")
		out, err := exec.Command(tool, "-source", source, "-library", "-backend", "cpp", "-exports", "Use", "-output", stem, "-bindings", path).CombinedOutput()
		if err == nil || bytes.Contains(out, []byte("panic:")) {
			t.Fatalf("bad binding %s: %s", bad, out)
		}
	}
	binding := write("bindings.json", "["+bind+"]")
	generate("cpp", "Strip", "unused binding", "-bindings", binding)
	// A bound implementation is opaque even if its Go body is unsupported.
	write("source/source.go", strings.Replace(src, "func native(x uint32)uint32", "func native(x uint32)uint32{ return x/2 }", 1))
	generate("cpp", "Use", "", "-check-sema", "-bindings", binding)
	write("source/source.go", src)
	for _, backend := range []string{"cpp", "rust"} {
		func() {
			ext := ".hpp"
			cc := "g++"
			if backend == "rust" {
				ext = ".rs"
				cc = "rustc"
			}
			for i := 0; i < 2; i++ {
				generate(backend, "Use,Strip,Add", "", "-bindings", binding)
				b, err := os.ReadFile(stem + ext)
				if err != nil || bytes.Contains(b, []byte("unrelated")) {
					t.Fatalf("bad output: %v %s", err, b)
				}
				if i == 0 {
					write("expected", string(b))
				} else if first, _ := os.ReadFile(filepath.Join(dir, "expected")); !bytes.Equal(first, b) {
					t.Fatal("nondeterministic output")
				}
			}
			if _, err := exec.LookPath(cc); err != nil {
				if os.Getenv("GOANY_NATIVE_REQUIRE_TOOLS") == "1" {
					t.Fatal(err)
				}
				t.Skip(err)
			}
			bin := filepath.Join(dir, "client.exe")
			if backend == "cpp" {
				write("other.cpp", "#include \"selected.hpp\"\nstd::uint32_t external_mask(std::uint32_t x){return x^7;}\n")
				write("client.cpp", "#include \"selected.hpp\"\nint main(){return goany::Strip({0x80000005})!=5 || goany::Use(1)!=6 || goany::Add(0xffffffff)!=0;}\n")
				run(cc, "-std=c++17", "client.cpp", "other.cpp", "-o", bin)
			} else {
				write("wrapper.rs", "mod selected;pub use selected::*;fn external_mask(x:u32)->u32{x^7}\n")
				write("client.rs", "extern crate selected;fn main(){assert_eq!(selected::Strip(selected::Value{Length:0x80000005}),5);assert_eq!(selected::Add(u32::MAX),0);assert_eq!(selected::Use(1),6);}\n")
				run(cc, "--edition=2021", "--crate-name", "selected", "--crate-type", "lib", "wrapper.rs", "-o", "libselected.rlib")
				run(cc, "--edition=2021", "client.rs", "--extern", "selected=libselected.rlib", "-o", bin)
			}
			run(bin)
		}()
	}
}
