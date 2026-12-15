package library

import (
	"bytes"
	"encoding/json"
	"fmt"
	"go/types"
	"io"
	"os"
	"strings"
)

type binding struct {
	Go     string   `json:"go"`
	Native string   `json:"native"`
	Params []string `json:"params"`
	Result string   `json:"result"`
}

func (p *program) bind(path string) error {
	if path == "" {
		return nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	var bindings []binding
	if err = dec.Decode(&bindings); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF || bindings == nil {
		return fmt.Errorf("expected one bindings array")
	}
	used := make(map[string]bool)
	for _, entry := range bindings {
		f, ok := p.pkg.Types.Scope().Lookup(entry.Go).(*types.Func)
		if !ok || p.bound[f] != "" || used[entry.Native] || !safeName(entry.Native) || entry.Native == "goany" {
			return fmt.Errorf("invalid or duplicate binding %q to %q", entry.Go, entry.Native)
		}
		sig := f.Type().(*types.Signature)
		if sig.TypeParams().Len() != 0 || sig.Variadic() || sig.Results().Len() != 1 || !matches(sig.Results().At(0), entry.Result) || entry.Params == nil || len(entry.Params) != sig.Params().Len() {
			return fmt.Errorf("signature mismatch for %s", entry.Go)
		}
		for i, a := range entry.Params {
			if !matches(sig.Params().At(i), a) {
				return fmt.Errorf("parameter %d mismatch for %s", i, entry.Go)
			}
		}
		p.bound[f] = entry.Native
		used[entry.Native] = true
	}
	return nil
}

func matches(v *types.Var, s string) bool {
	return scalar(v.Type(), false) != "" && (s == "bool" || strings.HasPrefix(s, "uint")) && types.Unalias(v.Type()).String() == s
}
