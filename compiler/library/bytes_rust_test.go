package library

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestByteEmissionPreservesOutput(t *testing.T) {
	dir := byteSource(t, `func F(dst,key []byte) ([]byte,int) {return append(dst,2),len(key)}`)
	out := filepath.Join(dir, "selected")
	if err := os.WriteFile(out+".rs", []byte("previous"), 0600); err != nil {
		t.Fatal(err)
	}
	opt := Options{Dir: dir, Exports: "F", Bytes: true, Backend: "rust", Output: out}
	for _, check := range []bool{true, false} {
		opt.Check = check
		if err := Generate(opt); err == nil || !strings.Contains(err.Error(), "computed expression") {
			t.Fatalf("want emission error, got %v", err)
		}
		if got, err := os.ReadFile(out + ".rs"); err != nil || string(got) != "previous" {
			t.Fatalf("changed output %q %v", got, err)
		}
	}
}

func TestByteEmissionRejectsNestedCopy(t *testing.T) {
	dir := byteSource(t, `import "bytes"
func F(dst,src []byte)([]byte,bool) {
 ok:=bytes.Equal(dst,src[copy(dst,src):])
 return dst,ok
}`)
	out := filepath.Join(dir, "nested")
	for _, check := range []bool{true, false} {
		err := Generate(Options{Dir: dir, Exports: "F", Bytes: true, Backend: "rust", Output: out, Check: check})
		if err == nil || !strings.Contains(err.Error(), "standalone copy") {
			t.Fatalf("want nested copy diagnostic, got %v", err)
		}
		if _, err := os.Stat(out + ".rs"); !os.IsNotExist(err) {
			t.Fatalf("unexpected artifact: %v", err)
		}
	}
}
