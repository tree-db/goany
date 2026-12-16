package library

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestEscapeRange(t *testing.T) {
	const source = `func Quote(out, data []byte) []byte {
 for _, value := range data {
   if value == 7 {
     out = append(out, 7, 42)
     continue
   }
   out = append(out, value)
 }
 return out
}`
	for _, tc := range []struct {
		name, from, to string
		fast           bool
	}{
		{"match", "", "", true},
		{"different marker", "value == 7", "value == 6", false},
		{"different payload", "append(out, value)", "append(out, value+1)", false},
		{"different byte", "7, 42", "5, 42", false},
		{"branch body", "continue", "out = append(out, 3); continue", false},
		{"no continue", "continue", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := byteSource(t, strings.Replace(source, tc.from, tc.to, 1))
			stem := filepath.Join(dir, "selected")
			if err := Generate(Options{Dir: dir, Exports: "Quote", Bytes: true, Backend: "rust", Output: stem}); err != nil {
				t.Fatal(err)
			}
			code, err := os.ReadFile(stem + ".rs")
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(code), "buf.truncate(pos)") != tc.fast {
				t.Fatalf("unexpected path for %s", tc.name)
			}
			if !tc.fast {
				return
			}
			if _, err := exec.LookPath("rustc"); err != nil && os.Getenv("GOANY_NATIVE_REQUIRE_TOOLS") != "1" {
				t.Skip("rustc is unavailable")
			}
			const client = `mod selected;
use selected::Quote;
fn main() {
 assert_eq!(Quote(None,None),None);
 assert_eq!(Quote(None,Some(&[])),None);
 assert_eq!(Quote(None,Some(&[7,0])),Some(vec![7,42,0]));
 for n in 1..=8 {
   for bits in 0..1<<n {
     let data:Vec<u8>=(0..n).map(|i| if bits & (1<<i) != 0 {7} else {255}).collect();
     let mut want=vec![8,9];
     for &b in &data {want.push(b); if b==7 {want.push(42)}}
     for cap in [2,want.len(),2*n+1,2*n+2,2*n+3] {
       let mut buf=Vec::with_capacity(cap);
       buf.extend_from_slice(&[8,9]);
       let ptr=buf.as_ptr();
       let out=Quote(Some(buf),Some(&data)).unwrap();
       assert_eq!(out,want);
       if want.len()<=cap {assert_eq!(ptr,out.as_ptr());assert_eq!(out.capacity(),cap);}
     }
   }
 }
}`
			runByteClient(t, dir, client)
		})
	}
}

func runByteClient(t *testing.T, dir, client string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "main.rs"), []byte(client), 0600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"rustc", "--edition=2021", "main.rs", "-o", "client.exe"}, {filepath.Join(dir, "client.exe")}} {
		cmd := exec.Command(args[0], args[1:]...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %v\n%s", args, err, out)
		}
	}
}

func TestByteExpressionTypes(t *testing.T) {
	if _, err := exec.LookPath("rustc"); err != nil && os.Getenv("GOANY_NATIVE_REQUIRE_TOOLS") != "1" {
		t.Skip(err)
	}
	for _, tc := range []struct{ name, source, check string }{
		{"blank slice", `func F(x int) int { var _ []byte = nil; return x }`, `assert_eq!(F(3),3);`},
		{"blank error", `func F(x int) int { var _ error = (nil); return x }`, `assert_eq!(F(4),4);`},
		{"blank tuple", `func F(src []byte) int { var _, a, _ []byte = nil, src, nil; return len(a) }`, `assert_eq!(F(Some(&[3,4])),2);`},
		{"blank side effect", `func F(i int) int { var _, _ byte = [1]byte{42}[i], 7; return i }`, `assert!(std::panic::catch_unwind(|| F(1)).is_err());`},
		{"complement", `func F(i int) int { return int(^[2]byte{1}[i]) }`, `assert_eq!(F(0),254); assert_eq!(F(1),255);`},
		{"wrap", `func F(i int) int { return int([1]byte{255}[i]+[1]byte{2}[i]) }`, `assert_eq!(F(0),1);`},
		{"nil", `func F(src []byte) []byte { var dst []byte; copy(dst,src); return dst }`, `assert_eq!(F(Some(&[42])),None); assert_eq!(F(None),None);`},
		{"choice", `func F(src []byte) []byte { var dst []byte; copy(dst,src); if len(src)>0{return src};return dst[:0] }`, `assert_eq!(F(Some(&[42])),Some(&[42][..]));assert_eq!(F(Some(&[])),None);`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := byteSource(t, tc.source)
			if err := Generate(Options{Dir: dir, Exports: "F", Bytes: true, Backend: "rust", Output: filepath.Join(dir, "selected")}); err != nil {
				t.Fatal(err)
			}
			runByteClient(t, dir, "mod selected; use selected::F; fn main(){"+tc.check+"}")
		})
	}
}
