package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestNativeUnsupportedBodies(t *testing.T) {
	root := t.TempDir()
	bin := filepath.Join(root, "goany.exe")
	if b, e := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); e != nil {
		t.Fatalf("%v %s", e, b)
	}
	for _, tc := range []struct{ name, source, reason string }{
		{"assembly", "func external()\nfunc main(){external()}", "requires a Go body"},
		{"instantiated", "import o \"example.org/test/owner\"\nfunc main(){_=o.NewGeneric[int]()}", "imported pointer result"},
		{"inferred", "import o \"example.org/test/owner\"\nfunc main(){_=o.Identity(&o.Owner{})}", "imported pointer result"},
		{"indirect", "import b \"example.org/test/bridge\"\nfunc main(){v:=b.Value();_=v.Pointer()}", "imported pointer result"},
		{"local-var", "import o \"example.org/test/owner\"\nfunc main(){var p = o.New(); println(p)}", "imported pointer result"},
		{"pool", "import lib \"example.org/test/owner\"\nfunc main(){a:=lib.New(); b:=lib.New(); if a==b { panic(1) }}", "imported pointer result"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := t.TempDir()
			if err := os.Mkdir(filepath.Join(d, "owner"), 0755); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(filepath.Join(d, "bridge"), 0755); err != nil {
				t.Fatal(err)
			}
			for name, body := range map[string]string{
				"go.mod":           "module example.org/test\n\ngo 1.24\n",
				"main.go":          "package main\n" + tc.source + "\n",
				"owner/owner.go":   "package owner\ntype Owner struct { id byte }\nfunc New() *Owner { return &Owner{id:1} }\nfunc NewGeneric[T any]() *Owner {return New()}\nfunc Identity[T any](v T) T {return v}\nfunc (v Owner) Pointer()*Owner{return &v}\n",
				"bridge/bridge.go": "package bridge\nimport o \"example.org/test/owner\"\nfunc Value()o.Owner{return o.Owner{}}\n",
			} {
				if err := os.WriteFile(filepath.Join(d, name), []byte(body), 0644); err != nil {
					t.Fatal(err)
				}
			}
			stem := filepath.Join(d, "generated")
			b, err := exec.Command(bin, "-source", d, "-output", stem, "-backend", "cpp", "-graphics-runtime", "none").CombinedOutput()
			msg := string(b)
			if err == nil || !strings.Contains(msg, tc.reason) || !strings.Contains(msg, "main.go:") || strings.Contains(msg, "panic:") {
				t.Fatalf("expected positioned error, got %v %s", err, b)
			}
			if _, err := os.Stat(stem + ".cpp"); !os.IsNotExist(err) {
				t.Fatal("invalid translation left output")
			}
		})
	}
}
