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
	write := func(t *testing.T, name, s string) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(s), 0644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	run := func(t *testing.T, name string, args ...string) {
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
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"-exports", "F"}, "-exports and -bindings require -library"},
		{[]string{"-bindings", "bindings.json"}, "-exports and -bindings require -library"},
		{[]string{"-library-bytes"}, "-library-bytes requires -library"},
	} {
		out, err := exec.Command(tool, tc.args...).CombinedOutput()
		if err == nil || strings.TrimSpace(string(out)) != tc.want {
			t.Fatalf("%v: want %q, got %v %s", tc.args, tc.want, err, out)
		}
	}
	write(t, "source/go.mod", "module example.org/lib\n\ngo 1.24\n")
	// A Go package with assembler declarations needs a non-Go source file.
	write(t, "source/external.s", "// external implementation supplied by the client\n")
	src := `package selected
 const high uint32=0x80000000
 type Value struct { Length uint32 }
 type v0 struct { X uint32 }
 type u32 struct { X uint32 }
 type helper0 struct { X uint32 }
 func ACopy(a v0) v0 { b := a; return b }
 func Count(a u32,b helper0) uint32 { return a.X+b.X }
 func helper(n uint32) uint32 {return n &^ high}
 func Strip(v Value) uint32 {x:=v.Length; if x&high!=0{x &^= high};return helper(x)}
 func Add(n uint32)uint32{return n+1}
 func native(x uint32)uint32
 func Use(x uint32)uint32{return native(x)}
 func Shift(x uint32)uint32{return (x<<2.0)>>(2.0/2)}
 func Oversized(x uint32)uint32{return native(x)<<32}
 func ShiftRight(x uint32)uint32{return native(x)>>33}
 func octet(x byte)byte
 func Byte(x byte)byte{return octet(x)}
 func unrelated(){ ch:=make(chan int); close(ch) }
 `
	write(t, "source/source.go", src)
	stem := filepath.Join(dir, "selected")
	generate := func(t *testing.T, backend, exports, want string, extra ...string) {
		t.Helper()
		args := []string{"-source", source, "-library", "-backend", backend, "-exports", exports, "-output", stem}
		output, err := exec.Command(tool, append(args, extra...)...).CombinedOutput()
		if (err != nil) != (want != "") || !strings.Contains(string(output), want) || bytes.Contains(output, []byte("panic:")) {
			t.Fatalf("%v: expected %q got %v %s", args, want, err, output)
		}
	}
	write(t, "source/source.go", `package selected
func Prefix(key []byte) []byte { return key[:len(key)] }
func Append(dst, key []byte) []byte { return append(dst, Prefix(key)...) }
`)
	generate(t, "rust", "Append,Prefix", "", "-library-bytes", "-check-sema")
	if _, err := os.Stat(stem + ".rs"); !os.IsNotExist(err) {
		t.Fatalf("byte check created a Rust artifact: %v", err)
	}
	write(t, "selected.rs", "prior output")
	generate(t, "rust", "Append,Prefix", "requires -check-sema", "-library-bytes")
	generate(t, "cpp", "Append,Prefix", "Rust backend", "-library-bytes", "-check-sema")
	generate(t, "rust", "Append,Missing", "invalid", "-library-bytes", "-check-sema")
	if contents, err := os.ReadFile(stem + ".rs"); err != nil || string(contents) != "prior output" {
		t.Fatalf("byte selection changed existing output: %q, %v", contents, err)
	}
	write(t, "source/source.go", src)
	generate(t, "cpp", "Strip", "", "-check-sema")
	generate(t, "cpp", "Missing", "invalid")
	generate(t, "cpp", "Strip,Strip", "duplicate")
	for _, name := range []string{"UINT32_WIDTH", "INT_FAST16_WIDTH", "SIZE_WIDTH", "UINT32_MAX", "INT_FAST8_MIN", "UINT_LEAST64_MAX", "SIZE_MAX", "INTPTR_MAX", "INTMAX_C", "UINT8_C", "WCHAR_MIN"} {
		write(t, "source/source.go", src+"func "+name+"(x uint32)uint32{return x}")
		generate(t, "cpp", name, "unsupported export name")
	}
	for _, bad := range []struct{ decl, reason string }{
		{"func Bad(x uint32)uint32{return x<<x}", "shift requires"},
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
		write(t, "source/source.go", src+bad.decl)
		generate(t, "cpp", "Bad", bad.reason)
	}
	if _, err := os.Stat(stem + ".hpp"); !os.IsNotExist(err) {
		t.Fatal("selection emitted an artifact")
	}
	write(t, "source/source.go", src)
	generate(t, "cpp", "Use", "requires a Go body")
	const bind = `{"go":"native","native":"external_mask","params":["uint32"],"result":"uint32"}`
	for _, bad := range []string{strings.Replace(bind, "{", `{"native":"alias",`, 1), strings.Replace(bind, "native", "missing", 1), bind + "," + bind, strings.Replace(bind, "uint32", "uint16", 1), strings.Replace(bind, "external_mask", "bad;code", 1),
		strings.Replace(bind, "external_mask", "Use", 1), strings.Replace(bind, "external_mask", "INT8_C", 1)} {
		path := write(t, "bindings.json", "["+bad+"]")
		out, err := exec.Command(tool, "-source", source, "-library", "-backend", "cpp", "-exports", "Use", "-output", stem, "-bindings", path).CombinedOutput()
		if err == nil || bytes.Contains(out, []byte("panic:")) {
			t.Fatalf("bad binding %s: %s", bad, out)
		}
	}
	for _, reserved := range []string{"in", "gen", "static_cast", "typeid"} {
		path := write(t, "bindings.json", "["+strings.Replace(bind, "external_mask", reserved, 1)+"]")
		for _, backend := range []string{"cpp", "rust"} {
			generate(t, backend, "Use", "invalid or duplicate binding", "-bindings", path)
			generate(t, backend, "Use", "invalid or duplicate binding", "-bindings", path, "-check-sema")
		}
	}
	binding := write(t, "bindings.json", "["+bind+"]")
	generate(t, "cpp", "Strip", "unused binding", "-bindings", binding)
	// A bound implementation is opaque even if its Go body is unsupported.
	write(t, "source/source.go", strings.Replace(src, "func native(x uint32)uint32", "func native(x uint32)uint32{ return x/2 }", 1))
	generate(t, "cpp", "Use", "", "-check-sema", "-bindings", binding)
	write(t, "source/source.go", src)
	const octet = `{"go":"octet","native":"external_byte","params":["uint8"],"result":"uint8"}`
	binding = write(t, "bindings.json", "["+bind+","+octet+"]")
	for _, backend := range []string{"cpp", "rust"} {
		t.Run(backend, func(t *testing.T) {
			ext := ".hpp"
			cc := "g++"
			if backend == "rust" {
				ext = ".rs"
				cc = "rustc"
			}
			for i := 0; i < 2; i++ {
				generate(t, backend, "ACopy,Count,Use,Strip,Add,Shift,Oversized,ShiftRight,Byte", "", "-bindings", binding)
				b, err := os.ReadFile(stem + ext)
				if err != nil || bytes.Contains(b, []byte("unrelated")) {
					t.Fatalf("bad output: %v %s", err, b)
				}
				if i == 0 {
					write(t, "expected", string(b))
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
				write(t, "other.cpp", `#include "selected.hpp"
unsigned calls = 0;
std::uint32_t external_mask(std::uint32_t x){++calls;return x^7;}
std::uint8_t external_byte(std::uint8_t x){return x^1;}
`)
				write(t, "client.cpp", `#include "selected.hpp"
extern unsigned calls;
int main(){
    return goany::ACopy({8}).X!=8 || goany::Count({1},{2})!=3 ||
        goany::Strip({0x80000005})!=5 || goany::Use(1)!=6 ||
        goany::Add(0xffffffff)!=0 || goany::Byte(2)!=3 ||
        goany::Shift(3)!=6 || goany::Oversized(1)!=0 || goany::ShiftRight(1)!=0 || calls!=3;
}
`)
				run(t, cc, "-std=c++17", "client.cpp", "other.cpp", "-o", bin)
			} else {
				write(t, "wrapper.rs", `mod selected;
pub use selected::*;
use std::sync::atomic::{AtomicU32, Ordering};
static CALLS: AtomicU32 = AtomicU32::new(0);
pub fn calls()->u32{CALLS.load(Ordering::Relaxed)}
fn external_mask(x:u32)->u32{CALLS.fetch_add(1, Ordering::Relaxed);x^7}
fn external_byte(x:u8)->u8{x^1}
`)
				write(t, "client.rs", `extern crate selected;
fn main(){
    assert_eq!(selected::ACopy(selected::goany_type_v0{X:8}).X,8);
    assert_eq!(selected::Count(selected::goany_type_u32{X:1},selected::goany_type_helper0{X:2}),3);
    assert_eq!(selected::Strip(selected::Value{Length:0x80000005}),5);
    assert_eq!(selected::Add(u32::MAX),0);
    assert_eq!(selected::Use(1),6);
    assert_eq!(selected::Byte(2),3);
    assert_eq!(selected::Shift(3),6);
    assert_eq!(selected::Oversized(1),0);
    assert_eq!(selected::ShiftRight(1),0);
    assert_eq!(selected::calls(),3);
}
`)
				run(t, cc, "--edition=2021", "--crate-name", "selected", "--crate-type", "lib", "wrapper.rs", "-o", "libselected.rlib")
				run(t, cc, "--edition=2021", "client.rs", "--extern", "selected=libselected.rlib", "-o", bin)
			}
			run(t, bin)
		})
	}
}
